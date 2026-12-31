import { Chip as DesignChip, Icon } from "@legion/design/ui";
import { Children, type MouseEvent, type ReactNode, type Ref } from "react";
import {
  askBlockPill,
  forcedColorsPressedOutline,
  pageComposer,
  pageComposerControl,
  pageFailedText,
  pageHairBg,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
  surfaceMutedStrongBg,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  dangerText,
  focusVisibleRing,
  pageInkFill,
  pageInkText,
  pageMutedText,
  secondaryButtonHoverBorder,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

type ChipTone = "neutral" | keyof typeof askBlockPill;

type ChipSize = ControlSize | "narrow-or-short";

type ChipPageShape = "ghost" | "pill" | { readonly composerKind: keyof typeof pageComposer.chipOn };

type ChipLook = ChipTone | "resting" | "warning";

const chipFrame =
  "inline-flex max-w-full items-center gap-1 rounded-full border text-xs font-medium";
const chipShape = `${chipFrame} shrink-0 whitespace-nowrap`;
const wrappingChipShape = `${chipFrame} min-w-0 text-left`;

const chipPadding: Record<ChipSize, string> = {
  ...controlPadding,
  "narrow-or-short": "min-h-8 px-2 py-1 narrow-or-short:min-h-11 narrow-or-short:max-w-40",
};

const chipColours: Record<ChipLook, string> = {
  resting: `${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`,
  warning: `${borderDefault} ${surfaceMutedBg} ${dangerText}`,
  neutral: `${borderStrong} ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  blocking: `${borderTransparent} ${askBlockPill.blocking.bg} ${askBlockPill.blocking.text}`,
  high: `${borderTransparent} ${askBlockPill.high.bg} ${askBlockPill.high.text}`,
  low: `${borderTransparent} ${askBlockPill.low.bg} ${askBlockPill.low.text}`,
  med: `${borderTransparent} ${askBlockPill.med.bg} ${askBlockPill.med.text}`,
};

const pageChipColours: Record<ChipLook, string> = {
  resting: `${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  warning: `${pageHairBorder} ${pagePaperBg} ${pageFailedText}`,
  neutral: `${pageInkFill} ${pageInkBorder}`,
  blocking: "border-page-failed bg-page-failed text-page-paper",
  high: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
  low: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
  med: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
};

const PAGE_PILL_TYPE = `px-3 py-0.5 text-sm leading-5 font-semibold ${focusVisibleRing} ${forcedColorsPressedOutline}`;

const pagePillShape = `max-w-full rounded-full border ${PAGE_PILL_TYPE}`;

const pageGhostShape = `max-w-full rounded-full ${PAGE_PILL_TYPE}`;

function pageShapeClass(shape: ChipPageShape, colours: string, selected: boolean): string {
  if (shape === "pill") return `${pagePillShape} ${colours}`;
  if (shape === "ghost") {
    return `${pageGhostShape} ${selected ? `${pageMarkBg} ${pageInkText}` : `${pageMutedText} ${pageRowHoverBg}`}`;
  }
  const kindColours = selected ? pageComposer.chipOn : pageComposer.chipOff;
  return `${pageComposer.chip} ${pageComposerControl} ${kindColours[shape.composerKind]}`;
}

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
  onClick: (event: MouseEvent<HTMLButtonElement>) => void;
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
  const texts = Children.toArray(children);
  if (
    tooltips &&
    size !== "narrow-or-short" &&
    named === undefined &&
    !warns &&
    !wraps &&
    texts.every((part) => typeof part === "string" || typeof part === "number")
  ) {
    return (
      <DesignChip
        {...hooks}
        aria-disabled={ariaDisabled}
        aria-expanded={ariaExpanded}
        aria-haspopup={ariaHasPopup}
        aria-label={ariaLabel}
        data-control={CONTROL.chip}
        label={texts.join("")}
        onClick={onClick}
        ref={ref}
        removable={removable === true}
        selected={selected}
        size={size}
        title={title}
        tone={tone === "neutral" ? "neutral" : tone === "blocking" ? "danger" : "muted"}
      />
    );
  }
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
      aria-description={named?.title}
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
      ) : typeof shape === "object" ? (
        children
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      )}
      {named !== undefined ? (
        <Icon name="close" />
      ) : removable ? (
        <span aria-hidden="true">×</span>
      ) : null}
    </button>
  );
}
