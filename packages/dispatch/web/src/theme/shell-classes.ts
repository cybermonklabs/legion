/**
 * Class strings of the shell every page draws first - the rail, the status corner, the page's
 * frame - and of the texts, borders, buttons, fields and callouts they share, with every string
 * one of them is built from. Every other class string of the theme, and every OKLCH pair with its
 * contrast check (`CONTRAST_CHECKS`), is in `classes.ts`: that module builds its pairs and
 * registers its checks as it loads, so any chunk that imports it carries all of them, and a
 * module that imports only this one carries none. A string here is still a static literal for
 * Tailwind's scanner, under the rules `classes.ts` states, and its pair and check are in that
 * module under the role's name. A string the shell comes to draw can move here; every importer
 * reads the module that holds its names.
 */

// Tailwind scans literal classes. Keep their spacing steps tied to the width calculation.
export const SHELL_MAIN_INSET_STEPS = 6;
export const SHELL_RAIL_INSET_STEPS = 20;
type InsetClass<Prefix extends string, Steps extends number> = `${Prefix}${Steps}`;
export const shellMainInset: InsetClass<"p-", typeof SHELL_MAIN_INSET_STEPS> = "p-6";
export const shellLeftRailInset: InsetClass<"xl:pl-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pl-20";
export const shellRightRailInset: InsetClass<"xl:pr-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pr-20";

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
/** The focus ring a list part's focus target draws: a board column, open or collapsed, an issue
 *  card, an issue row and an Inbox row. */
export const listFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;
/** Decorative highlight for an agent pane that can receive a dragged row: the focus accent's
 *  rule and ring, and a wash of `rail-badge`'s `sky-500`, which is fixed in both schemes, as
 *  `brushBand` washes `quote-accent`'s. */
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
/** A small circular status dot inline next to an agent's name (the agent state mark's filled
 * dot for a running session) — unlike the `STATUS_CONNECTED_BG`/`STATUS_OFFLINE_BG` pill
 * palettes of `classes.ts`, it has no label text of its own, so it uses a bolder, more saturated
 * fill to stay legible at that size. Purely decorative — no contrast check applies. */
export const liveDotBg = "bg-dot-success";
/** The agent state mark's rings (`features/refs/SessionName.tsx`), beside `liveDotBg`'s filled dot
 * for a running session: a session that has missed its heartbeats without ending is a solid
 * amber ring, one the registry no longer lists a hollow slate ring, and one whose state is
 * unknown (no successful registry read yet, or the latest failed) a dashed neutral ring. Filled,
 * amber, hollow and dashed are the distinction that does not rest on colour alone.
 * Decorative — the mark's own `aria-label` names the state, so no contrast check applies. */
export const stalledDotBorder = "border-dot-warning";
export const offlineDotBorder = "border-ink-disabled";
export const unknownDotBorder = "border-dot-unknown";
/** The primary submit/CTA button: one fixed background+text color pair in both schemes
 * (white on sky-700, unchanged from light to dark — `bg-sky-600` with white text measured
 * 4.02:1, under AA; `sky-700` measures 5.86:1). Owns its own text color so no caller writes a
 * raw `text-white` literal. */
export const primaryButtonBg = "bg-primary text-on-accent";
export const primaryButtonHoverBg = "hover:bg-primary-hover";
/** The primary hover while the button can be pressed: `not-refused:` (`styles.css`) skips a
 *  `disabled` button and one refused with `aria-disabled` alike. */
export const primaryButtonEnabledHoverBg = "not-refused:hover:bg-primary-hover";
export const secondaryButtonText = "text-ink-secondary";
export const secondaryButtonBorder = "border-line-strong";
export const secondaryButtonHoverBorder = "not-refused:hover:border-accent";
/** A secondary button that cannot be pressed, `disabled` or refused (`refused:`, `styles.css`). */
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
/** The secondary button that stands beside a `primaryButton` as its pair - Discard beside
 *  Approve, Continue in Deep beside Continue - at the same height: its 1 px border and 7 px of
 *  padding make the primary's 8 px, so the two read as one row of choices. */
export const secondaryButtonPaired = `shrink-0 rounded-lg border px-3 py-[7px] text-sm font-medium whitespace-nowrap ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`;
/** A secondary button held down while what it opens shows: History while History shows
 *  (`aria-pressed`), Filters while the filters show (`aria-expanded`). The border takes the
 *  focus accent and the fill `selectedCardBg`'s shades, so its `secondaryButtonText` words are
 *  "secondary text on callout-info", whose shades the fill shares; no new check is needed. */
export const pressedButtonAccent = "aria-pressed:border-focus aria-pressed:bg-callout-info";
export const expandedButtonAccent = "aria-expanded:border-focus aria-expanded:bg-callout-info";
/** The ring of a radio the page draws rather than the browser (the browser's own ring all but
 *  vanished on the dark card), filled in the focus accent once chosen. The ring is `TEXT_MUTED`'s
 *  shades, which "muted text on surface" already holds at 4.5:1 on a card, above the 3:1 a
 *  control's boundary needs (WCAG 1.4.11); the chosen fill is `FOCUS_ACCENT`, which "focus ring
 *  on surface" holds at 3:1. */
export const radioRing = "border-ink-muted checked:border-focus";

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
export const pageInkText = "text-page-ink";
export const pageMutedText = "text-page-muted";
export const pageQuietText = "text-page-quiet";
export const pageLineBorder = "border-page-line";
/** The header's one filled control, Approve, filled with the page's ink as the composer's Send
 *  is (the prototype's own palette: the issue page draws no application blue). */
export const pageInkFill = "bg-page-ink text-page-paper";
/** The children's progress as a row of segments, one per child (the prototype's `.segs`): done
 *  in the passed green, in progress in the in-progress blue, the rest in the hairline grey. The
 *  two counts beside it say the same in words, so the bar is decoration. */
export const pageSegmentDoneBg = "bg-page-passed";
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
/** A spinner's ring: a text-coloured circle with a clear top, which its caller sizes and spins. */
export const spinnerRing = "rounded-full border-2 border-current border-t-transparent";
export const card = "border-line bg-surface";
export const canvasText = "bg-canvas text-ink-primary";
