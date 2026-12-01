import type { ReactNode, Ref } from "react";
import {
  askBlockPill,
  forcedColorsPressedOutline,
  pageComposer,
  pageComposerControl,
  pageHairBorder,
  pageInkBorder,
  pagePaperBg,
  surfaceMutedStrongBg,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  dangerText,
  focusVisibleRing,
  pageInkFill,
  pageMutedText,
  secondaryButtonHoverBorder,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

/** The fill a chip takes while selected: the neutral strong surface, or an ask urgency's badge
 *  (the margin composer's Urgency row). At rest every tone is the same quiet outlined pill. */
export type ChipTone = "neutral" | keyof typeof askBlockPill;

/** How much room a chip takes in its row outside `NoTooltips`: a control's size
 *  (`controlPadding`), or `narrow-or-short`, a recipient of a composer that compacts on a narrow
 *  or short screen (the Agents page's broadcast, `styles.css`'s `narrow-or-short`): 32 px tall,
 *  and on such a screen the 44 px touch target and at most 10rem wide, so several share a line. */
export type ChipSize = ControlSize | "narrow-or-short";

/** Which of the issue page's chips a chip inside `NoTooltips` draws: the page's own chip, or its
 *  composer's kind chip (`theme/classes.ts`'s `pageComposer`), smaller, outlined in the kind's
 *  colour at rest and filled with it while pressed, and on a phone drawn only while the box holds
 *  the caret. */
export type ChipPageShape = "chip" | { readonly composerKind: keyof typeof pageComposer.chipOn };

/** Outside `NoTooltips`: the chip's shape and type, on one line or with its words wrapping
 *  (`wraps`), where it narrows with its row and its lines start at its left; and a chip at rest,
 *  the quiet outlined pill every tone shares, its words in the danger colour where it warns. */
const chipFrame =
  "inline-flex max-w-full items-center gap-1 rounded-full border text-xs font-medium";
const chipShape = `${chipFrame} shrink-0 whitespace-nowrap`;
const wrappingChipShape = `${chipFrame} min-w-0 text-left`;
const restingChip = `${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;
const warningChip = `${borderDefault} ${surfaceMutedBg} ${dangerText}`;

const chipPadding: Record<ChipSize, string> = {
  ...controlPadding,
  "narrow-or-short": "min-h-8 px-2 py-1 narrow-or-short:min-h-11 narrow-or-short:max-w-40",
};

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

/** The class a chip inside `NoTooltips` takes: the page's own chip, or the composer's kind chip,
 *  whose words `pageComposerControl` centres in the box's 24 px target (`styles.css`). */
function pageChipClass(shape: ChipPageShape, selected: boolean): string {
  if (shape === "chip") return selected ? pageChip.selected : pageChip.resting;
  const colours = selected ? pageComposer.chipOn : pageComposer.chipOff;
  return `${pageComposer.chip} ${pageComposerControl} ${colours[shape.composerKind]}`;
}

/**
 * The one interactive chip: a single element carrying the border and the fill, so the outline
 * is always the shaded shape (a border on a tall button wrapped around a small `Pill` draws a
 * bigger ring than the fill). `selected` renders `aria-pressed` and the selected fill;
 * `removable` makes the whole chip the remove control. Removable with `true`, it appends a `×`
 * glyph no screen reader reads, so the host names the action in `aria-label` (`Remove Label:
 * docs filter`); with `{ title }`, the chip is named by its words and the ` ✕` after them, and
 * outside `NoTooltips` its `title` says what a press removes (the Agents broadcast's `Remove
 * Planner from this broadcast`). The chip is never wider than its row. Inside `NoTooltips` it is
 * one of the page's own chips, chosen by the page's context as `SearchBox` chooses `pageField`,
 * and by its host among the page's shapes (`pageShape`): the page's padding, type and colours,
 * its words wrapping, and no title. Elsewhere it carries the 44 px hit area, the words end in an
 * ellipsis if they do not fit, and the host can pass the whole text as `title`, or has them wrap
 * (`wraps`), where no title is drawn; there `size` buys room back in a crowded row, and gives the
 * touch target up only where a mouse is the pointer, and `warns` draws the words of a value the
 * host's act leaves out in the danger colour. A chip that opens a panel - the control row's
 * `+N more` - says so (`aria-expanded`, `aria-haspopup`) and hands the panel its button as the
 * anchor (`ref`). `hooks` are the host's own `data-*` attributes, which its checks find it by
 * (`data-verification-chip`, `data-plan-view`, `data-composer-kind`); the chip's `data-control`
 * stays its own.
 */
export function Chip({
  "aria-disabled": ariaDisabled,
  "aria-expanded": ariaExpanded,
  "aria-haspopup": ariaHasPopup,
  "aria-label": ariaLabel,
  children,
  hooks,
  onClick,
  pageShape = "chip",
  ref,
  removable = false,
  selected,
  size = "comfortable",
  title,
  tone = "neutral",
  warns = false,
  wraps = false,
}: {
  "aria-disabled"?: boolean;
  "aria-expanded"?: boolean;
  "aria-haspopup"?: "dialog";
  "aria-label"?: string;
  children: ReactNode;
  hooks?: { readonly [name: `data-${string}`]: string };
  onClick: () => void;
  pageShape?: ChipPageShape;
  ref?: Ref<HTMLButtonElement>;
  removable?: boolean | { readonly title: string };
  selected?: boolean;
  size?: ChipSize;
  title?: string;
  tone?: ChipTone;
  warns?: boolean;
  wraps?: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const named = typeof removable === "object" ? removable : undefined;
  const resting = warns ? warningChip : restingChip;
  const className = tooltips
    ? `${wraps ? wrappingChipShape : chipShape} ${chipPadding[size]} ${secondaryButtonHoverBorder} ${
        selected === true ? selectedChip[tone] : resting
      }`
    : pageChipClass(pageShape, selected === true);
  return (
    <button
      {...hooks}
      aria-disabled={ariaDisabled}
      aria-expanded={ariaExpanded}
      aria-haspopup={ariaHasPopup}
      aria-label={ariaLabel}
      aria-pressed={selected}
      className={className}
      data-control={CONTROL.chip}
      onClick={onClick}
      ref={ref}
      title={tooltips ? named?.title : undefined}
      type="button"
    >
      {tooltips && !wraps ? (
        <TruncatedText title={title}>{children}</TruncatedText>
      ) : !tooltips && pageShape !== "chip" ? (
        // The composer's kind chip spaces its glyph and its word with its own `gap-1`, so they
        // stay two items of its row.
        children
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      )}
      {named !== undefined ? " ✕" : removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
