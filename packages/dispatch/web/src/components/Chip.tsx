import type { ReactNode, Ref } from "react";
import {
  askBlockPill,
  forcedColorsPressedOutline,
  pageComposer,
  pageComposerControl,
  pageControlHeight,
  pageControlHitArea,
  pageFailedText,
  pageHairBg,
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

/** The fill a chip of `Chip`'s own shape or the page's pill takes while selected: the neutral
 *  fill, or an ask urgency's colour (the margin composer's Urgency row). At rest every tone is the
 *  same quiet outlined pill. */
type ChipTone = "neutral" | keyof typeof askBlockPill;

/** How much room `Chip`'s own shape takes in its row, inside `NoTooltips` as outside: a
 *  control's size (`controlPadding`), or `narrow-or-short`, a recipient of a composer that
 *  compacts on a narrow or short screen (the Agents page's broadcast, `styles.css`'s
 *  `narrow-or-short`): 32 px tall, and on such a screen the 44 px touch target and at most 10rem
 *  wide, so several share a line. */
type ChipSize = ControlSize | "narrow-or-short";

/** One of the issue page's own shapes, which a host inside `NoTooltips` may pick in place of
 *  `Chip`'s own: the page's pill (the prototype's chip), a part of the page's segmented control
 *  (`ChipSegments`), or its composer's kind chip (`theme/classes.ts`'s `pageComposer`), smaller,
 *  outlined in the kind's colour at rest and filled with it while pressed, and on a phone drawn
 *  only while the box holds the caret. */
type ChipPageShape =
  | "pill"
  | "segment"
  | { readonly composerKind: keyof typeof pageComposer.chipOn };

/** What a chip of `Chip`'s own shape or the page's pill says by its colours: selected, its tone;
 *  else whether it warns or rests. */
type ChipLook = ChipTone | "resting" | "warning";

/** `Chip`'s own shape and type, on one line or with its words wrapping (`wraps`), where it
 *  narrows with its row and its lines start at its left. */
const chipFrame =
  "inline-flex max-w-full items-center gap-1 rounded-full border text-xs font-medium";
const chipShape = `${chipFrame} shrink-0 whitespace-nowrap`;
const wrappingChipShape = `${chipFrame} min-w-0 text-left`;

const chipPadding: Record<ChipSize, string> = {
  ...controlPadding,
  "narrow-or-short": "min-h-8 px-2 py-1 narrow-or-short:min-h-11 narrow-or-short:max-w-40",
};

/** `Chip`'s own colours outside `NoTooltips`, as on `main`: at rest the quiet outlined pill every
 *  tone shares, its words in the danger colour where it warns; selected, the neutral strong
 *  surface or an ask urgency's badge. */
const chipColours: Record<ChipLook, string> = {
  resting: `${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`,
  warning: `${borderDefault} ${surfaceMutedBg} ${dangerText}`,
  neutral: `${borderStrong} ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  blocking: `${borderTransparent} ${askBlockPill.blocking.bg} ${askBlockPill.blocking.text}`,
  high: `${borderTransparent} ${askBlockPill.high.bg} ${askBlockPill.high.text}`,
  low: `${borderTransparent} ${askBlockPill.low.bg} ${askBlockPill.low.text}`,
  med: `${borderTransparent} ${askBlockPill.med.bg} ${askBlockPill.med.text}`,
};

/** `Chip`'s own colours inside `NoTooltips`, the page's: at rest its hairline, its paper and its
 *  muted words, the words in its failed red where the chip warns; selected, filled with its ink,
 *  or with the page's colour for an ask urgency, the colours `inbox/AskCard.tsx`'s
 *  `PAGE_URGENCY_ACCENT` gives an ask: blocking the failed red, high the waiting orange (in its
 *  darker `page-waiting-text`, which the page's paper words are registered on), med the
 *  questions' blue and low the hairline grey, each under words `theme/classes.ts` registers on
 *  it. No hover colour: `controlHoverBorder`'s sky is none of the page's. */
const pageChipColours: Record<ChipLook, string> = {
  resting: `${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  warning: `${pageHairBorder} ${pagePaperBg} ${pageFailedText}`,
  neutral: `${pageInkFill} ${pageInkBorder}`,
  blocking: "border-page-failed bg-page-failed text-page-paper",
  high: "border-page-waiting-text bg-page-waiting-text text-page-paper",
  low: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
  med: "border-page-question bg-page-question text-page-paper",
};

/** The page's pill (the prototype's chip): its shape, type, focus ring and forced-colours mark.
 *  Its colours are the page's colours of the chip's look, as `Chip`'s own shape takes them inside
 *  `NoTooltips`: at rest the page's hairline, paper and muted words, the words in its failed red
 *  where the chip warns; selected, its ink, or the page's colour of its tone. */
const pagePillShape = `max-w-full rounded-full border px-3 py-0.5 text-sm leading-5 font-semibold ${focusVisibleRing} ${forcedColorsPressedOutline}`;

/** One part of the page's segmented control, which stands in its frame (`ChipSegments`):
 *  borderless, the frame being its border, at the page's control height with its hit area by
 *  touch (design part 4), in the page's type and focus ring. */
const pageSegmentShape = `inline-flex items-center rounded-full px-3 text-sm leading-5 font-semibold ${pageControlHeight} ${pageControlHitArea} ${focusVisibleRing}`;

/** The class of the page's shape a host picks: the page's pill, in `colours`, the page's colours
 *  of the chip's look; a part of the segmented control, filled with the page's ink while pressed
 *  and in its muted words at rest, whatever its tone and whether it warns, since the part that is
 *  on is all it says; or the composer's kind chip, in its kind's colours at rest or pressed
 *  whatever the chip's tone and whether it warns, since its kind is its tone, and whose words
 *  `pageComposerControl` centres in the box's 24 px target (`styles.css`). */
function pageShapeClass(shape: ChipPageShape, colours: string, selected: boolean): string {
  if (shape === "pill") return `${pagePillShape} ${colours}`;
  if (shape === "segment") return `${pageSegmentShape} ${selected ? pageInkFill : pageMutedText}`;
  const kindColours = selected ? pageComposer.chipOn : pageComposer.chipOff;
  return `${pageComposer.chip} ${pageComposerControl} ${kindColours[shape.composerKind]}`;
}

/**
 * The frame of the issue page's segmented control: the parts of one control side by side in one
 * rounded frame of the page's hairline on its paper, each part a `Chip` of the segmented shape
 * (`pageShape="segment"`), borderless inside it, the part that is on filled with the page's ink
 * (Plan's Chart and Steps, design part 5.5). It is a group named by `aria-label`, and carries the
 * host's `hooks` (`data-plan-switch`).
 */
export function ChipSegments({
  "aria-label": ariaLabel,
  children,
  hooks,
}: {
  "aria-label": string;
  children: ReactNode;
  hooks?: { readonly [name: `data-${string}`]: string };
}): ReactNode {
  return (
    // biome-ignore lint/a11y/useSemanticElements: the parts of one control; a fieldset would draw a frame of its own over the control's.
    <div
      {...hooks}
      aria-label={ariaLabel}
      className={`inline-flex shrink-0 rounded-full border ${pageHairBorder} ${pagePaperBg}`}
      role="group"
    >
      {children}
    </div>
  );
}

/**
 * The one interactive chip: a single element carrying the border and the fill, so the outline
 * is always the shaded shape (a border on a tall button wrapped around a small `Pill` draws a
 * bigger ring than the fill). `selected` renders `aria-pressed` and the selected fill, in the
 * colour of its `tone`; `removable` makes the whole chip the remove control. Removable with
 * `true`, it appends a `×` glyph no screen reader reads, so the host names the action in
 * `aria-label` (`Remove Label: docs filter`); with `{ title }`, the chip is named by its words and
 * the ` ✕` after them, and outside `NoTooltips` its `title` says what a press removes (the Agents
 * broadcast's `Remove Planner from this broadcast`).
 *
 * Its shape is its host's. By default it is `Chip`'s own, inside `NoTooltips` as outside: it
 * carries the 44 px hit area, and `size` buys room back in a crowded row, giving the touch target
 * up only where a mouse is the pointer; its words end in an ellipsis if they do not fit, and
 * outside `NoTooltips` the host can pass the whole text as `title`, or the host has them wrap
 * (`wraps`), where the host's `title` is not drawn. Inside `NoTooltips` the host may pick one of
 * the issue page's own shapes instead (`pageShape`): the page's pill, with the page's padding and
 * type and its words wrapping; a part of the page's segmented control (`"segment"`), one of the
 * borderless parts that stand side by side in one frame (`ChipSegments`), its word the button's
 * own text; or the composer's kind chip. `Chip`'s own shape and the pill are never wider than
 * their row; a part and the composer's kind chip have no such bound.
 *
 * Its colours are the page's inside `NoTooltips`, chosen by the page's context as `SearchBox`
 * chooses `pageField`, and `main`'s elsewhere; inside `NoTooltips` it draws no title either.
 * `warns` draws the words of a value the host's act leaves out in the danger colour, the page's
 * failed red inside `NoTooltips`, on the page's pill as on `Chip`'s own shape, and selected the
 * pill takes the colour of its `tone` as that shape does. A part of the segmented control and the
 * composer's kind chip keep colours of their own, whatever the `tone` and `warns`: a part's ink
 * while pressed and the page's muted words at rest, the kind chip its kind's, its kind being its
 * tone. A chip that opens a panel - the control row's `+N more` - says so (`aria-expanded`,
 * `aria-haspopup`) and hands the panel its button as the anchor (`ref`). `hooks` are the host's
 * own `data-*` attributes, which its checks find it by (`data-verification-chip`,
 * `data-plan-view`, `data-composer-kind`); the chip's `data-control` stays its own.
 */
export function Chip({
  "aria-disabled": ariaDisabled,
  "aria-expanded": ariaExpanded,
  "aria-haspopup": ariaHasPopup,
  "aria-label": ariaLabel,
  children,
  hooks,
  onClick,
  pageShape,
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
  // The page's shape the host picked, which only `NoTooltips` draws; with none the chip keeps
  // its own.
  const shape = tooltips ? undefined : pageShape;
  const look: ChipLook = selected === true ? tone : warns ? "warning" : "resting";
  const colours = tooltips
    ? `${secondaryButtonHoverBorder} ${chipColours[look]}`
    : pageChipColours[look];
  const className =
    shape === undefined
      ? `${wraps ? wrappingChipShape : chipShape} ${chipPadding[size]} ${colours}`
      : pageShapeClass(shape, colours, selected === true);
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
      {shape === undefined && !wraps ? (
        <TruncatedText title={tooltips ? title : undefined}>{children}</TruncatedText>
      ) : typeof shape === "object" || shape === "segment" ? (
        // The composer's kind chip spaces its glyph and its word with its own `gap-1`, so they
        // stay two items of its row; a part of the segmented control draws its word as the
        // button's own text.
        children
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      )}
      {named !== undefined ? " ✕" : removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
