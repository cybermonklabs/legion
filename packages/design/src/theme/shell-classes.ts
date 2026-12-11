/**
 * Shared class strings for shell surfaces, navigation and controls: text, backgrounds, borders,
 * buttons, fields and callouts. `classes.ts` owns their colour pairs and contrast registrations;
 * importing only this module loads none. Every class string is a static literal for Tailwind's
 * scanner. Product-specific insets, agent dots and PAGE_* roles stay in Dispatch.
 */

export const surfaceBg = "bg-surface";
export const surfaceMutedBg = "bg-surface-muted";
/** An `animate-pulse` skeleton placeholder: `SURFACE_MUTED`'s shades reused directly (both
 * `slate-100` and `slate-200` skeletons in the app already resolve to the same dark-scheme
 * `slate-800`; this consolidates the light side to one shade). */
export const skeletonBg = surfaceMutedBg;
export const textPrimaryOnCanvas = "text-ink-primary";
export const textSecondaryOnCanvas = "text-ink-secondary";
export const textSecondaryOnSurface = "text-ink-secondary";
export const textMutedOnSurface = "text-ink-muted";
export const textMutedOnSurfaceMuted = "text-ink-muted-strong";
/** A dialog/composer "Close" button: secondary at rest, primary-emphasis on hover. Not
 * registered separately — both ends reuse `TEXT_SECONDARY`/`TEXT_PRIMARY`'s own checks. */
export const dismissButtonText = "text-ink-secondary hover:text-ink-primary";
/** A disclosure chevron: disabled-shade at rest, secondary-emphasis on hover. */
export const disclosureButtonText = "text-ink-disabled hover:text-ink-secondary";
/** A "dismiss"/cancel affordance already showing muted text: secondary-emphasis on hover. */
export const textMutedHoverToSecondary = "text-ink-muted hover:text-ink-secondary";
export const kbdHint = `${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;
export const borderDefault = "border-line";
export const borderStrong = "border-line-strong";
export const focusVisibleRing = "focus-visible:ring-focus";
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
/** The primary submit/CTA button: one fixed background+text color pair in both schemes
 * (white on sky-700, unchanged from light to dark — `bg-sky-600` with white text measured
 * 4.02:1, under AA; `sky-700` measures 5.86:1). Owns its own text color so no caller writes a
 * raw `text-white` literal. */
export const primaryButtonBg = "bg-primary text-on-accent";
export const primaryButtonHoverBg = "hover:bg-primary-hover";
/** The primary hover while the button can be pressed: `not-refused:` (`css/variants.css`)
 *  skips a `disabled` button and one refused with `aria-disabled` alike. */
export const primaryButtonEnabledHoverBg = "not-refused:hover:bg-primary-hover";
export const secondaryButtonText = "text-ink-secondary";
export const secondaryButtonBorder = "border-line-strong";
export const secondaryButtonHoverBorder = "not-refused:hover:border-accent";
/** A button that cannot be pressed, `disabled` or refused (`refused:`, `css/variants.css`). */
export const secondaryButtonDisabledText = "refused:text-ink-disabled";
/** An input/select/textarea's resting border and background, plus its focus border. Pass
 * `recessed: true` when the control sits inside a `SURFACE` card (its dark background needs to
 * read one level below the card, i.e. `SURFACE_RECESSED`); leave it `false` when the control
 * sits directly on `CANVAS` (its dark background reads one level above the canvas, i.e. plain
 * `SURFACE`). Both branches are complete literal strings — Tailwind's scanner sees both,
 * regardless of which one is returned at runtime. */
export function inputClasses(recessed: boolean): string {
  return recessed
    ? "border-line-strong bg-surface-recessed focus:border-focus"
    : "border-line-strong bg-surface focus:border-focus";
}
/** The shape of both compact secondary buttons: a 44 px tap target through phone widths, 28 px
 *  from `sm`. */
const secondaryButtonCompactShape =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2";
/** The compact secondary button the Architecture lists, the component picker and the broadcast
 *  Sends strip share. */
export const secondaryButtonCompact = `${secondaryButtonCompactShape} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;
/** `secondaryButtonCompact` with `dangerText` in place of `secondaryButtonText`, for a compact
 *  destructive action (e.g. removing a row) without composing two `text-` utilities. */
export const secondaryButtonCompactDanger = `${secondaryButtonCompactShape} ${secondaryButtonBorder} ${dangerText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;

/** The full-size secondary button: the outline twin of `primaryButton`, which a dialog's Cancel
 *  and a header's second action wear, with the same padding and text size as the filled button
 *  beside it. It differs in two things: a 44 px tap target, which `primaryButton` sets no
 *  minimum for, and a lighter label, `font-medium` to that button's `font-semibold`.
 *  `secondaryButtonCompact` is the smaller one a dense strip wears. */
export const secondaryButton = `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;

// The navigation rail's class strings: each a single Tailwind class, constant-dark, not a
// light/dark pair. `classes.ts` says why and registers their contrast.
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
/** The Inbox count uses amber because it means the viewer, not merely any agent, must act. */
export const railNeedsYouBadgeBg = "bg-rail-needs-you";
export const railNeedsYouBadgeText = "text-rail";
export const backdrop50 = "bg-backdrop/50";
/** A layout-preserving invisible border: reserves the border's width so a hover/focus state
 * that adds a real border doesn't shift the element, or so a loading skeleton matches its live
 * counterpart's box size exactly. Transparent has no color to differ between schemes — no
 * scheme override, no contrast check. */
export const borderTransparent = "border-transparent";
/** Hides text while reserving its layout space, e.g. a skeleton placeholder revealing its own
 * pulsing background instead of the real (not-yet-loaded) text. Same reasoning as
 * `borderTransparent`. */
export const textTransparent = "text-transparent";
export const card = "border-line bg-surface";
export const canvasText = "bg-canvas text-ink-primary";
