import type { ReactNode, Ref } from "react";
import { chipTone } from "../theme/classes";
import { borderTransparent } from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";
import { CHIP_CLASS, FOCUS_RING_CLASS } from "./recipes";
import { useTooltips } from "./surface";
import { TruncatedText } from "./TruncatedText";

type ChipTone = "neutral" | keyof typeof chipTone;

type ChipSize = ControlSize | "narrow-or-short";

type ChipLook = ChipTone | "resting" | "warning";

/** `Chip`'s own shape and type: the sheet's chip (`CHIP_CLASS`) less its padding and colours,
 *  which the chip's size and look give, on one line or with its words wrapping (`wraps`), where
 *  it narrows with its row and its lines start at its left. */
const chipFrame = `${CHIP_CLASS.replace(" border-border bg-surface px-2 py-1", "").replace(" text-text", "")} max-w-full font-medium ${FOCUS_RING_CLASS}`;
const chipShape = `${chipFrame} shrink-0 whitespace-nowrap`;
const wrappingChipShape = `${chipFrame} min-w-0 text-left`;

const chipPadding: Record<ChipSize, string> = {
  ...controlPadding,
  "narrow-or-short": "min-h-8 px-2 py-1 narrow-or-short:min-h-11 narrow-or-short:max-w-40",
};

const chipColours: Record<ChipLook, string> = {
  resting: "border-border bg-surface text-text-muted",
  warning: "border-border bg-surface text-danger",
  neutral: "border-border-strong bg-surface-hover text-text",
  blocking: `${borderTransparent} ${chipTone.blocking.bg} ${chipTone.blocking.text}`,
  high: `${borderTransparent} ${chipTone.high.bg} ${chipTone.high.text}`,
  low: `${borderTransparent} ${chipTone.low.bg} ${chipTone.low.text}`,
  med: `${borderTransparent} ${chipTone.med.bg} ${chipTone.med.text}`,
};

/**
 * The one interactive chip: a single element carrying the border and the fill, so the outline
 * is always the shaded shape (a border on a tall button wrapped around a small `Pill` draws a
 * bigger ring than the fill). `selected` renders `aria-pressed` and the selected fill, in the
 * colour of its `tone`; `removable` makes the whole chip the remove control, so the chip stays
 * one button drawn in the sheet's chip look (`CHIP_CLASS`), where `FoundationChip` splits its
 * press and its remove into two. Removable with
 * `true`, it appends a `×` glyph no screen reader reads, so the host names the action in
 * `aria-label` (`Remove Label: docs filter`); with `{ title }`, the chip is named by its words and
 * the ` ✕` after them, and when `useTooltips()` permits it the title says what a press removes.
 *
 * Its shape is its host's. By default it keeps `Chip`'s own 44 px hit area. `size` buys room
 * back in a crowded row, giving up that target only where a mouse is the pointer. Its words
 * end in an ellipsis unless `wraps` asks for wrapping. While `useTooltips()` permits it, the
 * host can pass the whole text as `title`; a wrapping chip never draws that title.
 * A chip that opens a
 * panel - the control row's `+N more` - says so (`aria-expanded`, `aria-haspopup`) and hands the
 * panel its button as the anchor (`ref`). `hooks` are the host's own `data-*` attributes, which
 * its checks find it by (`data-verification-chip`, `data-plan-view`, `data-composer-kind`); the
 * chip's `data-control` stays its own.
 */
export function Chip({
  "aria-disabled": ariaDisabled,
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
  const look: ChipLook = selected === true ? tone : warns ? "warning" : "resting";
  const colours = `not-refused:hover:border-accent ${chipColours[look]}`;
  const className = `${wraps ? wrappingChipShape : chipShape} ${chipPadding[size]} ${colours}`;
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
      {!wraps ? (
        <TruncatedText title={tooltips ? title : undefined}>{children}</TruncatedText>
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      )}
      {named !== undefined ? " ✕" : removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
