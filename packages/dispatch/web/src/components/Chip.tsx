import { Chip as DesignChip } from "@legion/design/ui";
import { Children, type MouseEvent, type ReactNode, type Ref } from "react";
import {
  askBlockPill,
  pageComposer,
  pageComposerControl,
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

type ChipTone = "neutral" | keyof typeof askBlockPill;

type ChipPageShape = { readonly composerKind: keyof typeof pageComposer.chipOn };

type ChipLook = ChipTone | "resting";

const chipShape =
  "inline-flex max-w-full shrink-0 items-center gap-1 rounded-full border text-xs font-medium whitespace-nowrap";

const chipColours: Record<ChipLook, string> = {
  resting: `${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`,
  neutral: `${borderStrong} ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  blocking: `${borderTransparent} ${askBlockPill.blocking.bg} ${askBlockPill.blocking.text}`,
  high: `${borderTransparent} ${askBlockPill.high.bg} ${askBlockPill.high.text}`,
  low: `${borderTransparent} ${askBlockPill.low.bg} ${askBlockPill.low.text}`,
  med: `${borderTransparent} ${askBlockPill.med.bg} ${askBlockPill.med.text}`,
};

const pageChipColours: Record<ChipLook, string> = {
  resting: `${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  neutral: `${pageInkFill} ${pageInkBorder}`,
  blocking: "border-page-failed bg-page-failed text-page-paper",
  high: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
  low: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
  med: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
};

function pageShapeClass(shape: ChipPageShape, selected: boolean): string {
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
  removable?: boolean;
  selected?: boolean;
  size?: ControlSize;
  title?: string;
  tone?: ChipTone;
}): ReactNode {
  const tooltips = useTooltips();
  const texts = Children.toArray(children);
  if (tooltips && texts.every((part) => typeof part === "string" || typeof part === "number")) {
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
        removable={removable}
        selected={selected}
        size={size}
        title={title}
        tone={tone === "neutral" ? "neutral" : tone === "blocking" ? "danger" : "muted"}
      />
    );
  }
  const shape = tooltips ? undefined : pageShape;
  const look: ChipLook = selected === true ? tone : "resting";
  const colours = tooltips
    ? `${secondaryButtonHoverBorder} ${chipColours[look]}`
    : pageChipColours[look];
  const className =
    shape === undefined
      ? `${chipShape} ${controlPadding[size]} ${colours}`
      : pageShapeClass(shape, selected === true);
  return (
    <button
      {...hooks}
      aria-disabled={ariaDisabled}
      aria-expanded={ariaExpanded}
      aria-haspopup={ariaHasPopup}
      aria-label={ariaLabel}
      aria-pressed={removable ? undefined : selected}
      className={className}
      data-control={CONTROL.chip}
      onClick={onClick}
      ref={ref}
      type="button"
    >
      {shape === undefined ? (
        <TruncatedText title={tooltips ? title : undefined}>{children}</TruncatedText>
      ) : (
        children
      )}
      {removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
