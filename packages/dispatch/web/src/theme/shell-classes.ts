export const SHELL_MAIN_INSET_STEPS = 6;
export const SHELL_RAIL_INSET_STEPS = 20;
type InsetClass<Prefix extends string, Steps extends number> = `${Prefix}${Steps}`;
export const shellMainInset: InsetClass<"p-", typeof SHELL_MAIN_INSET_STEPS> = "p-6";
export const shellLeftRailInset: InsetClass<"xl:pl-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pl-20";
export const shellRightRailInset: InsetClass<"xl:pr-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pr-20";

export const surfaceBg = "bg-surface";
export const surfaceMutedBg = "bg-surface-muted";
export const skeletonBg = surfaceMutedBg;
export const textPrimaryOnCanvas = "text-ink-primary";
export const textSecondaryOnCanvas = "text-ink-secondary";
export const textSecondaryOnSurface = "text-ink-secondary";
export const textMutedOnSurface = "text-ink-muted";
export const textMutedOnSurfaceMuted = "text-ink-muted-strong";
export const dismissButtonText = "text-ink-secondary hover:text-ink-primary";
export const disclosureButtonText = "text-ink-disabled hover:text-ink-secondary";
export const textMutedHoverToSecondary = "text-ink-muted hover:text-ink-secondary";
export const kbdHint = `${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;
export const borderDefault = "border-line";
export const borderStrong = "border-line-strong";
export const focusVisibleRing = "focus-visible:ring-focus";
export const pressClearance = "xl:any-pointer-coarse:gap-y-6";
export const pressClearanceMore = "xl:any-pointer-coarse:has-[[data-layout-more]]:gap-y-6";
export const pressClearanceMoreAcross = "xl:any-pointer-coarse:has-[[data-layout-more]]:gap-x-6";
export const pressClearanceAroundMore =
  "xl:any-pointer-coarse:has-[[data-layout-more]]:gap-y-2 xl:any-pointer-coarse:has-[[data-layout-more]]:py-1";
export const pressClearanceAbove = "xl:any-pointer-coarse:pt-3";
export const pressClearanceAround = "xl:any-pointer-coarse:py-3";
export const detailsValue =
  "flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:break-word]";
export const pressClearanceStack = "xl:any-pointer-coarse:space-y-6";
export const pressClearanceAcross = "xl:any-pointer-coarse:gap-x-6";
export const pressClearanceAroundAnyWidth = "any-pointer-coarse:py-3";
export const listFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;
export const pressClearanceCompact = "xl:any-pointer-coarse:gap-y-3";
export const workspaceDropTarget = {
  border: "border-focus",
  ring: "ring-focus",
  resting: "bg-rail-badge/5",
  over: "bg-rail-badge/20",
};
export const linkText = "text-link";
export const linkHoverText = "hover:text-link-hover";
export const dangerText = "text-danger";
export const calloutDangerBorder = "border-callout-danger-line";
export const calloutDangerBg = "bg-callout-danger";
export const calloutWarningBorder = "border-callout-warning-line";
export const calloutWarningBg = "bg-callout-warning";
export const calloutWarningText = "text-callout-warning-title";
export const badgeBlocking = {
  bg: "bg-badge-danger",
  text: "text-badge-danger-ink",
};
export const statusConnecting = {
  bg: "bg-badge-warning",
  text: "text-warning-ink",
};
export const liveDotBg = "bg-dot-success";
export const stalledDotBorder = "border-dot-warning";
export const offlineDotBorder = "border-ink-disabled";
export const unknownDotBorder = "border-dot-unknown";
export const primaryButtonBg = "bg-primary text-on-accent";
export const primaryButtonHoverBg = "hover:bg-primary-hover";
export const primaryButtonEnabledHoverBg = "not-refused:hover:bg-primary-hover";
export const secondaryButtonText = "text-ink-secondary";
export const secondaryButtonBorder = "border-line-strong";
export const secondaryButtonHoverBorder = "not-refused:hover:border-accent";
export const secondaryButtonDisabledText = "refused:text-ink-disabled";
export function inputClasses(recessed: boolean): string {
  return recessed
    ? "border-line-strong bg-surface-recessed focus:border-focus"
    : "border-line-strong bg-surface focus:border-focus";
}
const secondaryButtonCompactShape =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2";
export const secondaryButtonCompact = `${secondaryButtonCompactShape} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;

export const secondaryButton = `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;

export const railBg = "bg-rail";
export const railBorder = "border-rail-raised";
export const railHoverBg = "hover:bg-rail-raised";
export const railText = "text-rail-ink";
export const railSecondaryText = "text-rail-ink-secondary";
export const railMutedText = "text-rail-ink-muted";
export const railAccentText = "text-rail-accent";
export const railAccentHoverText = "hover:text-rail-accent-hover";
export const railHoverText = "hover:text-rail-ink";
export const railActiveBg = "bg-rail-raised";
export const railFocusOverlayBg = "focus:bg-rail";
export const railFocusOverlayText = "focus:text-rail-ink";
export const railDangerText = "text-rail-danger";
export const railBadgeBg = "bg-rail-badge";
export const railBadgeText = "text-rail";
export const railNeedsYouBadgeBg = "bg-rail-needs-you";
export const railNeedsYouBadgeText = "text-rail";
export const pageInkText = "text-page-ink";
export const pageMutedText = "text-page-muted";
export const pageQuietText = "text-page-quiet";
export const pageLineBorder = "border-page-line";
export const pageInkFill = "bg-page-ink text-page-paper";
export const pageSegmentDoneBg = "bg-page-passed";
export const backdrop50 = "bg-backdrop/50";
export const borderTransparent = "border-transparent";
export const textareaBorderTransparent = "[&_textarea]:border-transparent";
export const textTransparent = "text-transparent";
export const card = "border-line bg-surface";
export const canvasText = "bg-canvas text-ink-primary";
