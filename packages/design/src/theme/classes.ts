import type { Swatch } from "./palette";
import * as P from "./palette";
import { badgeBlocking, primaryButtonBg, primaryButtonEnabledHoverBg } from "./shell-classes";

/**
 * One of the two places a component-facing colour-token className string gets built: this
 * module, and `shell-classes.ts`, which holds strings of the shell, apart from the pairs and
 * checks this one builds as it loads. Every exported class string of either
 * is a **static literal** — Tailwind's build-time scanner (`@tailwindcss/vite`) finds which
 * utility classes to generate by reading source files as plain text; it does not evaluate
 * JavaScript, so a class name assembled at runtime by concatenating a prefix variable with a
 * swatch-name variable never appears as literal text anywhere, and Tailwind silently omits it
 * from the built stylesheet. The portable `checks/classes-in-build-css.ts` checks every token
 * against the production CSS selected by each app's `DesignApp`;
 * `checks/no-raw-colors.ts` additionally rejects a hyphen glued directly onto a template
 * expression, the construction that assembles a class name at runtime.
 *
 * A component imports its colour recipes instead of writing a colour utility literal directly.
 * The portable `checks/no-raw-colors.ts` scans the source roots of each app's `DesignApp`,
 * beside the package's own controls, with that app's explicit exemptions.
 * A new component cannot bypass the recipes, and a colour change has one definition to edit.
 *
 * `CONTRAST_CHECKS` is built up alongside each role that pairs text against a background, using
 * the OKLCH swatches from `palette.ts` (contrast math has no Tailwind-scanning constraint — it
 * never touches a className). Keeping each literal string and its OKLCH pair next to each other
 * is what keeps them from drifting apart; a string kept in `shell-classes.ts` has its pair and
 * check here under the role's name, so that module builds no pair.
 */

export type ColorPair = Readonly<Record<"light" | "dark", Swatch>>;

export function pair(light: Swatch, dark = light): ColorPair {
  return { dark, light };
}

export interface ContrastCheck {
  readonly description: string;
  readonly foreground: ColorPair;
  readonly background: ColorPair;
  /** WCAG 2 AA: 4.5:1 for normal text, 3:1 for large text (>=24px, or >=19px bold) and for the
   * boundary of a focus indicator against its background. */
  readonly minRatio: 4.5 | 3;
}

export const CONTRAST_CHECKS: ContrastCheck[] = [];

export function registerText(
  description: string,
  foreground: ColorPair,
  background: ColorPair,
  minRatio: 4.5 | 3 = 4.5
): void {
  CONTRAST_CHECKS.push({ background, description, foreground, minRatio });
}

/** Every shared class-role `@theme` token declared in `packages/design/css/tokens.css`,
 *  paired with the OKLCH swatches it draws in the light and dark schemes. Exported `ColorPair`
 *  constants and `CONTRAST_CHECKS` derive from this table so the stylesheet tokens and contrast
 *  checks share one source of truth. */
export const THEME_COLORS = {
  canvas: pair(P.SLATE_50, P.SLATE_950),
  surface: pair(P.WHITE, P.SLATE_900),
  "surface-recessed": pair(P.WHITE, P.SLATE_950),
  "surface-muted": pair(P.SLATE_100, P.SLATE_800),
  "surface-muted-strong": pair(P.SLATE_200, P.SLATE_700),
  "ink-primary": pair(P.SLATE_900, P.SLATE_100),
  "ink-secondary": pair(P.SLATE_700, P.SLATE_300),
  "ink-muted": pair(P.SLATE_500, P.SLATE_400),
  "ink-muted-strong": pair(P.SLATE_600, P.SLATE_400),
  "ink-disabled": pair(P.SLATE_400, P.SLATE_600),
  "split-action-refused-ink": pair(P.SLATE_400, P.SLATE_500),
  "status-pill-ink": pair(P.SLATE_800, P.SLATE_200),
  line: pair(P.SLATE_200, P.SLATE_800),
  "line-strong": pair(P.SLATE_300, P.SLATE_700),
  "dot-unknown": pair(P.SLATE_400, P.SLATE_500),
  focus: pair(P.SKY_600, P.SKY_400),
  accent: pair(P.SKY_500, P.SKY_400),
  "accent-soft": pair(P.SKY_400, P.SKY_300),
  link: pair(P.SKY_700, P.SKY_400),
  "link-hover": pair(P.SKY_900, P.SKY_300),
  "filter-active-ink": pair(P.SKY_700, P.SKY_300),
  "resize-hover": pair(P.SKY_300, P.SKY_700),
  "callout-info": pair(P.SKY_50, P.SKY_950),
  "callout-info-line": pair(P.SKY_200, P.SKY_900),
  "callout-info-title": pair(P.SKY_950, P.SKY_300),
  "badge-info": pair(P.SKY_100, P.SKY_950),
  "badge-info-ink": pair(P.SKY_800, P.SKY_300),
  "badge-info-raised": pair(P.SKY_100, P.SKY_900),
  danger: pair(P.ROSE_700, P.ROSE_400),
  "danger-hover": pair(P.ROSE_900, P.ROSE_300),
  "danger-hover-line": pair(P.ROSE_300, P.ROSE_800),
  "callout-danger": pair(P.ROSE_50, P.ROSE_950),
  "callout-danger-line": pair(P.ROSE_200, P.ROSE_900),
  "callout-danger-title": pair(P.ROSE_950, P.ROSE_300),
  "badge-danger": pair(P.ROSE_100, P.ROSE_950),
  "badge-danger-ink": pair(P.ROSE_800, P.ROSE_300),
  "badge-danger-raised": pair(P.ROSE_100, P.ROSE_900),
  "diff-removed-ink": pair(P.ROSE_950, P.ROSE_100),
  "dot-danger": pair(P.ROSE_500, P.ROSE_400),
  "code-error": pair(P.WHITE, P.ROSE_950),
  "code-error-ink": pair(P.SLATE_900, P.ROSE_300),
  "warning-ink": pair(P.AMBER_800, P.AMBER_300),
  "warning-line": pair(P.AMBER_700, P.AMBER_400),
  "callout-warning": pair(P.AMBER_50, P.AMBER_950),
  "callout-warning-line": pair(P.AMBER_200, P.AMBER_900),
  "callout-warning-title": pair(P.AMBER_950, P.AMBER_300),
  "badge-warning": pair(P.AMBER_100, P.AMBER_950),
  "badge-warning-raised": pair(P.AMBER_100, P.AMBER_900),
  "search-hit-ink": pair(P.AMBER_950, P.AMBER_100),
  "dot-warning": pair(P.AMBER_500, P.AMBER_400),
  success: pair(P.EMERALD_700, P.EMERALD_400),
  "success-hover": pair(P.EMERALD_900, P.EMERALD_300),
  "success-strong": pair(P.EMERALD_600, P.EMERALD_400),
  "callout-success": pair(P.EMERALD_50, P.EMERALD_950),
  "callout-success-line": pair(P.EMERALD_200, P.EMERALD_900),
  "callout-success-body": pair(P.EMERALD_800, P.EMERALD_300),
  "diff-added": pair(P.EMERALD_100, P.EMERALD_900),
  "diff-added-ink": pair(P.EMERALD_950, P.EMERALD_100),
  "status-connected": pair(P.EMERALD_100, P.EMERALD_950),
  "dot-success": pair(P.EMERALD_500, P.EMERALD_400),
  "on-accent": pair(P.WHITE),
  primary: pair(P.SKY_700),
  "primary-hover": pair(P.SKY_800),
  checkbox: pair(P.SKY_600),
  "quote-accent": pair(P.SKY_400),
  "quote-accent-success": pair(P.EMERALD_400),
  backdrop: pair(P.SLATE_950),
  rail: pair(P.SLATE_950),
  "rail-raised": pair(P.SLATE_800),
  "rail-ink": pair(P.SLATE_100),
  "rail-ink-secondary": pair(P.SLATE_300),
  "rail-ink-muted": pair(P.SLATE_400),
  "rail-accent": pair(P.SKY_300),
  "rail-accent-hover": pair(P.SKY_200),
  "rail-danger": pair(P.ROSE_300),
  "rail-badge": pair(P.SKY_500),
  "rail-needs-you": pair(P.AMBER_500),
} as const satisfies Readonly<Record<string, ColorPair>>;

/** The tint tokens a class utility names directly (translucent scrims and rules, no OKLCH
 *  swatch). */
export const THEME_TINTS = ["details-scrim", "split-button-rule", "selection-bar-tint"] as const;

// ---------------------------------------------------------------------------------------------
// Canvas and surfaces
// ---------------------------------------------------------------------------------------------

export const CANVAS = THEME_COLORS.canvas;
export const SURFACE = THEME_COLORS.surface;
export const SURFACE_MUTED = THEME_COLORS["surface-muted"];
export const SURFACE_MUTED_STRONG = THEME_COLORS["surface-muted-strong"];
/** An input recessed inside a `SURFACE` card needs to read as a level below it. */
export const SURFACE_RECESSED = THEME_COLORS["surface-recessed"];

export const surfaceMutedHoverBg = "hover:bg-surface-muted";
export const surfaceMutedStrongBg = "bg-surface-muted-strong";
/** The split button (`components/SplitButton.tsx`): one control in two halves, its
 *  action and the chevron that opens the card's other actions, with a thin rule between them.
 *  While the action can be pressed the control is the primary fill with a light rule; while it
 *  cannot (no option picked yet) the control is an outline, the action in the disabled shade
 *  and the chevron in secondary text, live, since the menu's actions wait on no answer. The
 *  frame's border is drawn in both states, the fill's own colour while live, so the control
 *  keeps its size. The rules are 1 px decorative lines, so no contrast check applies. */
export const splitButtonLiveFrame = "border-primary";
export const splitButtonRefusedFrame = "border-line-strong bg-surface";
export const splitButtonRule = "bg-split-button-rule";
export const splitButtonRuleRefused = "bg-line-strong";
/** The action half while it is disabled or refused: the disabled shade, which WCAG does not hold
 *  to a contrast ratio (SC 1.4.3 exempts an inactive control), so it is written under `refused:`. */
export const splitButtonRefusedAction =
  "refused:cursor-not-allowed refused:text-split-action-refused-ink";
export const splitButtonRefusedLive = "text-ink-secondary hover:bg-surface-muted";
/** A menu item's fill while the pointer or the focus is on it, and the rule between a menu's
 *  groups (the card's actions menu). A refused item (`aria-disabled`, so it keeps the focus and
 *  its tooltip says why) takes the disabled shade and lights under neither. */
export const menuItemActiveBg = "not-refused:hover:bg-surface-muted focus-visible:bg-surface-muted";
export const menuItemRefusedText = "refused:cursor-default refused:text-ink-disabled";
export const menuRule = "bg-line";
export const surfaceRecessedBg = "bg-surface-recessed";

// ---------------------------------------------------------------------------------------------
// Text
// ---------------------------------------------------------------------------------------------

export const TEXT_PRIMARY = THEME_COLORS["ink-primary"];
export const TEXT_SECONDARY = THEME_COLORS["ink-secondary"];
export const TEXT_MUTED = THEME_COLORS["ink-muted"];
/** Disabled text is WCAG-exempt (inactive controls, SC 1.4.11) — deliberately not registered. */
export const TEXT_DISABLED = THEME_COLORS["ink-disabled"];
/** `TEXT_MUTED` (slate-500) measures 4.35:1 on `SURFACE_MUTED`'s light shade (slate-100) — under
 * AA. This pairing needs its own, slightly stronger light shade to actually clear 4.5:1. */
export const TEXT_MUTED_ON_SURFACE_MUTED = THEME_COLORS["ink-muted-strong"];

export const textPrimaryOnSurface = "text-ink-primary";
export const textMutedOnCanvas = "text-ink-muted";
export const textPrimaryOnSurfaceMuted = "text-ink-primary";
export const textSecondaryOnSurfaceMuted = "text-ink-secondary";
export const textMutedOnSelectedCard = "text-ink-muted-strong";
/** A toggle already showing secondary text: primary-emphasis on hover (e.g. an editable field's
 * placeholder-affordance button). */
export const textSecondaryHoverToPrimary = "text-ink-secondary hover:text-ink-primary";
/** `SURFACE_MUTED` used as a disabled-state background (e.g. a `<select>` that greys out rather
 * than just dimming its text). */
export const surfaceMutedDisabledBg = "disabled:bg-surface-muted";

registerText("primary text on canvas", TEXT_PRIMARY, CANVAS);
registerText("primary text on surface", TEXT_PRIMARY, SURFACE);
registerText("secondary text on canvas", TEXT_SECONDARY, CANVAS);
registerText("secondary text on surface", TEXT_SECONDARY, SURFACE);
registerText("muted text on canvas", TEXT_MUTED, CANVAS);
registerText("muted text on surface", TEXT_MUTED, SURFACE);
registerText("primary text on surface-muted", TEXT_PRIMARY, SURFACE_MUTED);
registerText("secondary text on surface-muted", TEXT_SECONDARY, SURFACE_MUTED);
registerText("split button chevron while the action is refused", TEXT_SECONDARY, SURFACE);
registerText(
  "split button chevron on its hover while the action is refused",
  TEXT_SECONDARY,
  SURFACE_MUTED
);
registerText("muted text on surface-muted", TEXT_MUTED_ON_SURFACE_MUTED, SURFACE_MUTED);
/** A card whose background switches between `SURFACE` (resting) and a stronger-tinted
 * background (selected/highlighted) reuses this stronger muted shade for both, rather than
 * conditionally swapping the text role with the background. */
registerText("muted text (surface-muted shade) on surface", TEXT_MUTED_ON_SURFACE_MUTED, SURFACE);

// ---------------------------------------------------------------------------------------------
// Borders and focus
// ---------------------------------------------------------------------------------------------

export const BORDER_DEFAULT = THEME_COLORS.line;
export const BORDER_STRONG = THEME_COLORS["line-strong"];
/** The one border-only "identify this state" case in the app: a focus indicator. Registered at
 * 3:1 against both `CANVAS` and `SURFACE`, since a focusable control can sit on either. */
export const FOCUS_ACCENT = THEME_COLORS.focus;
/** A card or row's hover affordance — decorative, not a focus indicator; not registered. */
export const CARD_HOVER_ACCENT = THEME_COLORS["accent-soft"];
/** An outline button or input's hover affordance — decorative; not registered. */
export const CONTROL_HOVER_ACCENT = THEME_COLORS.accent;

/** A plain (non-accent) hover affordance on an editable field that otherwise has no border,
 * e.g. an inline title showing its editability on hover without a persistent outline. */
export const borderStrongHover = "hover:border-line-strong";
export const focusBorder = "focus:border-focus";
/** `focusBorder` for a wrapper that paints the field of the control focused inside it. */
export const focusWithinBorder = "focus-within:border-focus";
export const focusRing = "focus:ring-focus";
/** `focusVisibleRing` for a wrapper whose focusable control is invisible inside it (e.g. a
 * native `<select>` laid over a badge): the ring shows on the wrapper when the control has
 * keyboard focus. */
export const hasFocusVisibleRing = "has-focus-visible:ring-focus";
export const cardHoverBorder = "hover:border-accent-soft";
/** The `cardHoverBorder` accent while the button can be pressed: `not-refused:` (`css/variants.css`)
 *  skips a `disabled` button and one held with `aria-disabled` alike, so it pairs with a button
 *  dimmed by `disabled:` classes and with one dimmed by `refused:` classes. */
export const enabledCardHoverBorder = "not-refused:hover:border-accent-soft";
export const controlHoverBorder = "hover:border-accent";
/** The pressed chip's mark under forced colours, where the system draws every chip's fill and
 * border alike. The system's text colour gives the selected chip a visible outline. */
export const forcedColorsPressedOutline =
  "forced-colors:aria-pressed:outline-2 forced-colors:aria-pressed:outline-offset-2 forced-colors:aria-pressed:outline-[CanvasText]";

registerText("focus ring on canvas", FOCUS_ACCENT, CANVAS, 3);
registerText("focus ring on surface", FOCUS_ACCENT, SURFACE, 3);

// ---------------------------------------------------------------------------------------------
// Links, danger, success
// ---------------------------------------------------------------------------------------------

export const LINK = THEME_COLORS.link;
export const LINK_HOVER = THEME_COLORS["link-hover"];
export const DANGER_TEXT = THEME_COLORS.danger;
export const DANGER_HOVER_TEXT = THEME_COLORS["danger-hover"];
export const DANGER_HOVER_BORDER = THEME_COLORS["danger-hover-line"];
export const SUCCESS_TEXT = THEME_COLORS.success;
export const SUCCESS_HOVER_TEXT = THEME_COLORS["success-hover"];

export const dangerHoverText = "hover:text-danger-hover";
export const dangerHoverBorder = "hover:border-danger-hover-line";
export const successText = "text-success";
export const successHoverText = "hover:text-success-hover";
/** A secondary/outline control that jumps straight to `DANGER_TEXT`'s own shades on hover
 * (stronger than `dangerHoverText`'s emphasis tier, e.g. "remove this row"). */
export const hoverToDangerText = "hover:text-danger";

registerText("link on surface", LINK, SURFACE);
registerText("link hover on surface", LINK_HOVER, SURFACE);
registerText("link on canvas", LINK, CANVAS);
registerText("link hover on canvas", LINK_HOVER, CANVAS);
registerText("danger text on surface", DANGER_TEXT, SURFACE);
registerText("danger text on canvas", DANGER_TEXT, CANVAS);
registerText("success text on surface", SUCCESS_TEXT, SURFACE);
registerText("success text on canvas", SUCCESS_TEXT, CANVAS);
export const tableFilterActive = "bg-badge-info-raised text-filter-active-ink";
registerText(
  "active table filter",
  THEME_COLORS["filter-active-ink"],
  THEME_COLORS["badge-info-raised"]
);
export const tableResizeActive = "bg-accent";
export const tableResizeHover = "hover:bg-resize-hover";
/** `linkText`, unqualified, also renders directly inside a `SURFACE_MUTED`/`SURFACE_RECESSED`
 * container in several places (an unfurled reference card, a Conversation turn's recessed quote
 * box) — `LINK` is a single fixed pair, so these are the same values already checked above, just
 * against a background that wasn't yet registered. */
registerText("link on surface-muted", LINK, SURFACE_MUTED);
registerText("link on surface-recessed", LINK, SURFACE_RECESSED);
registerText("secondary text on surface-recessed", TEXT_SECONDARY, SURFACE_RECESSED);
registerText("muted text on surface-recessed", TEXT_MUTED, SURFACE_RECESSED);

// ---------------------------------------------------------------------------------------------
// Callouts (border + background + title/body text triplets)
// ---------------------------------------------------------------------------------------------

export const CALLOUT_DANGER_BORDER = THEME_COLORS["callout-danger-line"];
export const CALLOUT_DANGER_BG = THEME_COLORS["callout-danger"];
export const CALLOUT_DANGER_TEXT = THEME_COLORS["callout-danger-title"];
export const CALLOUT_WARNING_BORDER = THEME_COLORS["callout-warning-line"];
export const CALLOUT_WARNING_BG = THEME_COLORS["callout-warning"];
export const CALLOUT_WARNING_TEXT = THEME_COLORS["callout-warning-title"];
export const CALLOUT_SUCCESS_BORDER = THEME_COLORS["callout-success-line"];
export const CALLOUT_SUCCESS_BG = THEME_COLORS["callout-success"];
export const CALLOUT_SUCCESS_TEXT = THEME_COLORS["success-hover"];
export const CALLOUT_INFO_BORDER = THEME_COLORS["callout-info-line"];
export const CALLOUT_INFO_BG = THEME_COLORS["callout-info"];
export const CALLOUT_INFO_TITLE_TEXT = THEME_COLORS["callout-info-title"];
/** Standalone warning/orphaned-anchor text that isn't inside a bordered callout box. */
export const INLINE_WARNING_TEXT = THEME_COLORS["warning-ink"];

export const calloutSuccessBorder = "border-callout-success-line";
export const calloutSuccessBg = "bg-callout-success";
export const calloutSuccessText = "text-success-hover";
/** The answered ask's quoted anchor and "who answered" timestamp inside the success callout —
 * `SUGGESTION_ADDED_TEXT`'s exact shades, reused here under their own name because this is a
 * different semantic role (callout body text, not a suggestion diff) even though the values
 * happen to coincide. */
export const CALLOUT_SUCCESS_BODY_TEXT = THEME_COLORS["callout-success-body"];
export const CALLOUT_SUCCESS_TIMESTAMP_TEXT = THEME_COLORS.success;
export const calloutSuccessBodyText = "text-callout-success-body";
export const calloutSuccessTimestampText = "text-success";
/** A blockquote's left-border accent stripe: purely decorative (2px, no text), so it stays one
 * fixed shade in both schemes rather than a scheme-switching role. */
export const quoteAccentBorder = "border-quote-accent";
export const successQuoteAccentBorder = "border-quote-accent-success";
/** A quoted anchor's body text (the quote itself, not the callout around it) — a recurring
 * pair distinct from `TEXT_SECONDARY`/`TEXT_MUTED` (AskCard, CommentsTab, and Composer all use
 * it verbatim for their anchor blockquotes). */
export const QUOTE_BODY_TEXT = THEME_COLORS["ink-muted-strong"];
export const quoteBodyText = "text-ink-muted-strong";
/** A selected/active card's accent border and background — `CALLOUT_INFO_BG`'s shades reused
 * for the fill, with a slightly bolder sky-500/400 border than `FOCUS_ACCENT` uses for a focus
 * ring (this is a resting selected state, not a focus indicator). */
export const SELECTED_CARD_BORDER = THEME_COLORS.accent;
export const SELECTED_CARD_BG = THEME_COLORS["callout-info"];
/** Option descriptions need a stronger muted role to clear AA on selected sky cards. */
export const TEXT_OPTION_DESCRIPTION = THEME_COLORS["ink-muted-strong"];
export const selectedCardBorder = "border-accent";
export const selectedCardBg = "bg-callout-info";
export const textOptionDescription = "text-ink-muted-strong";
/** A native checkbox's `accent-color` fill: fixed, not paired — accent-color has no reliable
 * scheme-variant support across browsers, and sky-600 already reads fine on either scheme's
 * checkbox chrome. */
export const checkboxAccent = "text-checkbox";
/** A drag handle's grip bar: `BORDER_STRONG`'s shades used as a background fill rather than a
 * border — purely decorative, no contrast check applies. */
export const dragHandleBg = "bg-line-strong";
/** A high-emphasis line (e.g. the original question) inside a success callout — `TEXT_PRIMARY`
 * rendered on `CALLOUT_SUCCESS_BG` rather than on `CANVAS`/`SURFACE`. */
export const textPrimaryOnSuccessCallout = "text-ink-primary";
export const calloutInfoBorder = "border-callout-info-line";
export const calloutInfoBg = "bg-callout-info";
export const calloutInfoTitleText = "text-callout-info-title";
export const inlineWarningText = "text-warning-ink";

registerText("danger callout text", CALLOUT_DANGER_TEXT, CALLOUT_DANGER_BG);
registerText("warning callout text", CALLOUT_WARNING_TEXT, CALLOUT_WARNING_BG);
registerText("success callout text", CALLOUT_SUCCESS_TEXT, CALLOUT_SUCCESS_BG);
registerText("primary text on success callout", TEXT_PRIMARY, CALLOUT_SUCCESS_BG);
registerText("success callout body text", CALLOUT_SUCCESS_BODY_TEXT, CALLOUT_SUCCESS_BG);
registerText("success callout timestamp text", CALLOUT_SUCCESS_TIMESTAMP_TEXT, CALLOUT_SUCCESS_BG);
registerText("quote body text on surface", QUOTE_BODY_TEXT, SURFACE);
registerText("info callout title text", CALLOUT_INFO_TITLE_TEXT, CALLOUT_INFO_BG);
registerText("inline warning text on surface", INLINE_WARNING_TEXT, SURFACE);
/** The text colours a mark draws over `SURFACE_MUTED`, the ground of a pill: a result's Pass and
 *  Fail, a check's state and a requirement's gap. Each mark gives its words one text colour, and
 *  never a second one on the element that already names one. */
registerText("success text on surface-muted", SUCCESS_TEXT, SURFACE_MUTED);
registerText("danger text on surface-muted", DANGER_TEXT, SURFACE_MUTED);
registerText("inline warning text on surface-muted", INLINE_WARNING_TEXT, SURFACE_MUTED);
/** `CALLOUT_INFO_BG` also backs the composer form and a selected margin card (`selectedCardBg`
 * reuses its exact shades under its own name), so primary, secondary, and stronger muted text
 * roles need contrast checks.
 */
registerText("primary text on callout-info", TEXT_PRIMARY, CALLOUT_INFO_BG);
registerText("secondary text on callout-info", TEXT_SECONDARY, CALLOUT_INFO_BG);
registerText(
  "muted text (surface-muted shade) on callout-info",
  TEXT_MUTED_ON_SURFACE_MUTED,
  CALLOUT_INFO_BG
);
registerText("quote body text on callout-info", QUOTE_BODY_TEXT, CALLOUT_INFO_BG);
registerText("inline warning text on callout-info", INLINE_WARNING_TEXT, CALLOUT_INFO_BG);
registerText("success text on callout-info", SUCCESS_TEXT, CALLOUT_INFO_BG);
registerText("danger text on callout-info", DANGER_TEXT, CALLOUT_INFO_BG);
registerText("link on callout-info", LINK, CALLOUT_INFO_BG);
registerText("primary text on selected card", TEXT_PRIMARY, SELECTED_CARD_BG);
registerText("option description text on selected card", TEXT_OPTION_DESCRIPTION, SELECTED_CARD_BG);
registerText("link text on selected card", LINK, SELECTED_CARD_BG);
/** The reference picker's rows wear it on the list's own recessed surface as well as on the
 *  fill of the highlighted row (`RefPickerList`), so the detail line reads the same either
 *  way. */
registerText(
  "option description text on surface-recessed",
  TEXT_OPTION_DESCRIPTION,
  SURFACE_RECESSED
);

// ---------------------------------------------------------------------------------------------
// Architecture tree: component fill bars and the trust outline
// ---------------------------------------------------------------------------------------------

/** A component's fill bar (`done/total`): the gray track is `SURFACE_MUTED_STRONG` on the row's
 * `SURFACE` card; the fill inside it is `SUCCESS_TEXT`'s shades, a UI boundary against the track
 * (3:1, like the focus ring). A component whose work is all done — and whose non-external
 * descendants all have work — renders the whole bar `progressFillDone`, a boundary against the
 * card itself. */
export const PROGRESS_TRACK = SURFACE_MUTED_STRONG;
export const PROGRESS_FILL = SUCCESS_TEXT;
export const PROGRESS_FILL_DONE = THEME_COLORS["success-strong"];
/** The hatched (dashed) outline every row wears while the model is not to be trusted — the last
 * import failed or the source has not been checked for two ticker intervals — paired with
 * `border-dashed`; a boundary against the row's card. */
export const TRUST_WARNING_BORDER = THEME_COLORS["warning-line"];

/** A decision its maker was unsure of: amber text and an amber rule on the leading edge, on the
 * Decisions tab's `Unsure:` paragraph and on the margin card beside a spec block it shaped, so a
 * reader sees which of the agent's choices it was not sure of. The text is a 4.5:1 pair on the
 * panel's surface and the rule a 3:1 boundary against it. */
export const DECISION_UNSURE_TEXT = THEME_COLORS["warning-ink"];
export const DECISION_UNSURE_BORDER = THEME_COLORS["warning-line"];

// ---------------------------------------------------------------------------------------------
// Suggestion and version diffs
// ---------------------------------------------------------------------------------------------

export const SUGGESTION_ADDED_BG = THEME_COLORS["callout-success"];
export const SUGGESTION_ADDED_TEXT = THEME_COLORS["callout-success-body"];
export const SUGGESTION_REMOVED_BG = THEME_COLORS["callout-danger"];
export const SUGGESTION_REMOVED_TEXT = THEME_COLORS["badge-danger-ink"];
export const DIFF_ADDED_BG = THEME_COLORS["diff-added"];
export const DIFF_ADDED_TEXT = THEME_COLORS["diff-added-ink"];
export const DIFF_REMOVED_BG = THEME_COLORS["badge-danger-raised"];
export const DIFF_REMOVED_TEXT = THEME_COLORS["diff-removed-ink"];

export const SEARCH_HIT_BG = THEME_COLORS["badge-warning"];
export const SEARCH_HIT_TEXT = THEME_COLORS["search-hit-ink"];

// ---------------------------------------------------------------------------------------------
// Badges (urgency, primary-artifact, connection status)
// ---------------------------------------------------------------------------------------------

export const BADGE_BLOCKING_BG = THEME_COLORS["badge-danger"];
export const BADGE_BLOCKING_TEXT = THEME_COLORS["badge-danger-ink"];
export const BADGE_HIGH_BG = THEME_COLORS["badge-warning"];
export const BADGE_HIGH_TEXT = THEME_COLORS["warning-ink"];
export const BADGE_MED_BG = THEME_COLORS["badge-info"];
export const BADGE_MED_TEXT = THEME_COLORS["badge-info-ink"];
export const BADGE_LOW_BG = SURFACE_MUTED;
export const BADGE_LOW_TEXT = TEXT_SECONDARY;
export const BADGE_PRIMARY_BG = THEME_COLORS["badge-info"];
export const BADGE_PRIMARY_TEXT = THEME_COLORS["badge-info-ink"];

export const badgeHigh = {
  bg: "bg-badge-warning",
  text: "text-warning-ink",
};
export const badgeMed = {
  bg: "bg-badge-info",
  text: "text-badge-info-ink",
};
export const badgeLow = {
  bg: "bg-surface-muted",
  text: "text-ink-secondary",
};
export const badgePrimary = {
  bg: "bg-badge-info",
  text: "text-badge-info-ink",
};

/** Priority is the only badge that uses a geometric tag rather than a pill. P2 and P3 stay
 * neutral so only genuinely urgent work competes with an ask's urgency accent. */
export const priorityBadge = [badgeBlocking, badgeHigh, badgeLow, badgeLow] as const;

/** Ask cards use a left border for urgency, keeping the distinction visible without spending
 * space in the card's content flow. */
export const askUrgencyBlockingBorder = "border-l-dot-danger";
export const askUrgencyHighBorder = "border-l-dot-warning";
export const askUrgencyMedBorder = "border-l-accent";
export const askUrgencyLowBorder = "border-l-ink-disabled";
/** Reusable urgency accents for cards that need priority without adding another chip to the
 * content flow. */
export const askUrgencyAccent = {
  blocking: askUrgencyBlockingBorder,
  high: askUrgencyHighBorder,
  low: askUrgencyLowBorder,
  med: askUrgencyMedBorder,
} as const;
/** The urgency pill on that tinted card, also the composer's urgency picker. The badge tones'
 * dark backgrounds are the same `*-950` shades as the tint, so a pill built from `badge*` would
 * vanish in dark mode; these lift the pill one step to `*-900` on dark and keep the badge text.
 * Low sits on the recessed surface and keeps the plain badge. */
export const ASK_BLOCK_PILL_BLOCKING_BG = THEME_COLORS["badge-danger-raised"];
export const ASK_BLOCK_PILL_HIGH_BG = THEME_COLORS["badge-warning-raised"];
export const ASK_BLOCK_PILL_MED_BG = THEME_COLORS["badge-info-raised"];
export const askBlockPill = {
  blocking: { bg: "bg-badge-danger-raised", text: badgeBlocking.text },
  high: { bg: "bg-badge-warning-raised", text: badgeHigh.text },
  low: badgeLow,
  med: { bg: "bg-badge-info-raised", text: badgeMed.text },
} as const;

registerText("primary text on danger callout", TEXT_PRIMARY, CALLOUT_DANGER_BG);
registerText("primary text on warning callout", TEXT_PRIMARY, CALLOUT_WARNING_BG);
registerText("primary text on surface-recessed", TEXT_PRIMARY, SURFACE_RECESSED);
registerText(
  "muted text (surface-muted shade) on danger callout",
  TEXT_MUTED_ON_SURFACE_MUTED,
  CALLOUT_DANGER_BG
);
registerText(
  "muted text (surface-muted shade) on warning callout",
  TEXT_MUTED_ON_SURFACE_MUTED,
  CALLOUT_WARNING_BG
);
registerText(
  "muted text (surface-muted shade) on surface-recessed",
  TEXT_MUTED_ON_SURFACE_MUTED,
  SURFACE_RECESSED
);
registerText("decision pill: blocking", BADGE_BLOCKING_TEXT, ASK_BLOCK_PILL_BLOCKING_BG);
registerText("decision pill: high", BADGE_HIGH_TEXT, ASK_BLOCK_PILL_HIGH_BG);
registerText("decision pill: med", BADGE_MED_TEXT, ASK_BLOCK_PILL_MED_BG);
registerText("danger text on danger callout", DANGER_TEXT, CALLOUT_DANGER_BG);
registerText("danger text on warning callout", DANGER_TEXT, CALLOUT_WARNING_BG);
registerText("danger text on surface-recessed", DANGER_TEXT, SURFACE_RECESSED);
/** The issue header's Status pick is a neutral control: its solid dot carries the state signal
 * while its label remains readable without requiring users to distinguish hues. */
export const STATUS_PILL_BG = THEME_COLORS["surface-muted"];
export const STATUS_PILL_TEXT = THEME_COLORS["status-pill-ink"];
export const statusPill = {
  bg: "bg-surface-muted",
  text: "text-status-pill-ink",
};
/** Decorative status-state dot inside `statusPill`; the adjacent selected value is its label. */
export const statusPillDot = "bg-ink-muted";

registerText("issue-status pill", STATUS_PILL_TEXT, STATUS_PILL_BG);

/** Outlined approval states remain distinct from filled status and label pills. */
export const approvalPill = {
  approved: "border-success text-success",
  awaiting: "border-warning-line text-warning-ink",
  changes_requested: "border-danger text-danger",
  draft: "border-dashed border-line-strong text-ink-secondary",
  stale: "border-warning-line text-warning-ink",
} as const;

registerText("approved approval pill", SUCCESS_TEXT, SURFACE);
registerText("awaiting approval pill", BADGE_HIGH_TEXT, SURFACE);
registerText("changes-requested approval pill", DANGER_TEXT, SURFACE);
registerText("stale approval pill", BADGE_HIGH_TEXT, SURFACE);

registerText("urgency:blocking badge", BADGE_BLOCKING_TEXT, BADGE_BLOCKING_BG);
registerText("urgency:high badge", BADGE_HIGH_TEXT, BADGE_HIGH_BG);
registerText("urgency:med badge", BADGE_MED_TEXT, BADGE_MED_BG);
registerText("urgency:low badge", BADGE_LOW_TEXT, BADGE_LOW_BG);
registerText("primary-artifact badge", BADGE_PRIMARY_TEXT, BADGE_PRIMARY_BG);
/** `badgeMed.text` (identical to `BADGE_MED_TEXT`) also renders standalone, without its own
 * `badgeMed.bg`, on top of an ambient `SURFACE`/`SURFACE_RECESSED` container - a reference chip
 * and a selection-menu action button both do this (`referencePillBorder`'s doc comment already
 * notes the reuse). */
registerText("badge text on surface", BADGE_MED_TEXT, SURFACE);
registerText("badge text on surface-recessed", BADGE_MED_TEXT, SURFACE_RECESSED);

export const STATUS_CONNECTED_BG = THEME_COLORS["status-connected"];
export const STATUS_CONNECTED_TEXT = THEME_COLORS["callout-success-body"];
export const STATUS_CONNECTING_BG = THEME_COLORS["badge-warning"];
export const STATUS_CONNECTING_TEXT = THEME_COLORS["warning-ink"];
export const STATUS_OFFLINE_BG = SURFACE_MUTED_STRONG;
export const STATUS_OFFLINE_TEXT = TEXT_SECONDARY;

registerText("connected pill", STATUS_CONNECTED_TEXT, STATUS_CONNECTED_BG);
registerText("connecting pill", STATUS_CONNECTING_TEXT, STATUS_CONNECTING_BG);
registerText("offline pill", STATUS_OFFLINE_TEXT, STATUS_OFFLINE_BG);

/** A live connection-status dot: fixed, solid fill per state, unlike the pale
 * `STATUS_CONNECTED_BG`/`STATUS_OFFLINE_BG` pill palettes above (a pill holds text and needs a
 * light background for contrast; a dot holds no text and needs a solid fill to stay visible at a
 * few pixels wide). Decorative — no contrast check applies, since the adjacent `sr-only` text
 * carries the accessible label. */
export const connectionDotConnected = "bg-dot-success";
export const connectionDotConnecting = "bg-dot-warning";
export const connectionDotOffline = "bg-dot-unknown";
export const connectionDotFailed = "bg-dot-danger";
// ---------------------------------------------------------------------------------------------
// Buttons and inputs
// ---------------------------------------------------------------------------------------------

export const PRIMARY_BUTTON_DISABLED_BG = THEME_COLORS["line-strong"];
/** A primary button that cannot be pressed, `disabled` or held with `aria-disabled`.
 * The `refused:` variant (`css/variants.css`) draws slate-700 on slate-300, reversed in dark:
 * 6.97:1 either way, since its label may be the only explanation on screen. */
export const primaryButtonDisabled =
  "refused:cursor-not-allowed refused:bg-line-strong refused:text-ink-secondary";
/** The whole primary button `components/RefusableButton.tsx` draws: shape, colours, the hover
 *  while it can be pressed and the look while it cannot. */
export const primaryButton = `rounded-lg px-3 py-2 text-sm font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`;

registerText("primary button text (resting)", THEME_COLORS["on-accent"], THEME_COLORS.primary);
registerText(
  "primary button text (hover)",
  THEME_COLORS["on-accent"],
  THEME_COLORS["primary-hover"]
);
registerText(
  "primary button text (disabled or refused)",
  THEME_COLORS["ink-secondary"],
  PRIMARY_BUTTON_DISABLED_BG
);

/** A text box that grows with its text up to half the height of the window (`field-sizing`), and
 *  past that scrolls. Below `xl` where a pointer is coarse, the touch floor's `min-height: 44px`
 *  replaces the box's own `min-h-24` and is one line tall. `field-sizing: content` ignores `rows`,
 *  so an empty box is drawn one line tall, even with a placeholder in WebKit. The two-line
 *  minimum uses `touch-floor` (`css/variants.css`), so it and the app's floor switch together at every
 *  default font size. The minimum is `!important` because the floor is in no cascade layer,
 *  and `1rem + 2px` accounts for `MentionField`'s `py-2` and `border`. With a mouse alone the
 *  box keeps its own `min-h-24`. */
export const growingField =
  "field-sizing-content max-h-[50vh] touch-floor:min-h-[calc(2lh+1rem+2px)]!";

// ---------------------------------------------------------------------------------------------
// The navigation rail: a deliberately constant-dark surface (unlike everything else in this
// file, it does not vary with `prefers-color-scheme` — it is a fixed brand rail, the same
// design GitHub/Linear/Notion use for their sidebars). Its class strings are in
// `shell-classes.ts`; their contrast is still registered here so a future rail color change
// can't silently drop below AA.
// ---------------------------------------------------------------------------------------------

registerText("rail primary text", THEME_COLORS["rail-ink"], THEME_COLORS.rail);
registerText("rail secondary text", THEME_COLORS["rail-ink-secondary"], THEME_COLORS.rail);
registerText("rail muted text", THEME_COLORS["rail-ink-muted"], THEME_COLORS.rail);
registerText("rail link text", THEME_COLORS["rail-accent"], THEME_COLORS.rail);
registerText("rail error text", THEME_COLORS["rail-danger"], THEME_COLORS.rail);
registerText("rail unread-count badge text", THEME_COLORS.rail, THEME_COLORS["rail-badge"]);
registerText("rail needs-you badge text", THEME_COLORS.rail, THEME_COLORS["rail-needs-you"]);
/** `railActiveBg` (a nav item's selected/hover state) is a lighter shade than the base rail —
 * secondary/accent rail text sitting on it needs its own check, since it's a different
 * background from `THEME_COLORS.rail` above. */
registerText(
  "rail accent text on rail active background",
  THEME_COLORS["rail-accent"],
  THEME_COLORS["rail-raised"]
);
registerText(
  "rail secondary text on rail active background",
  THEME_COLORS["rail-ink-secondary"],
  THEME_COLORS["rail-raised"]
);

/** A modal/drawer/sheet backdrop: a fixed translucent black, unchanged between schemes (a
 * backdrop is never itself read as text or a surface color — no contrast check applies). */
export const backdrop40 = "bg-backdrop/40";

/** An invisible fill, same reasoning as `borderTransparent` (an editable field that only shows
 * its surface color once something else — a hover border, a focus ring — signals it's live). */
export const bgTransparent = "bg-transparent";

/** The active-tab underline/indicator border: identical values to `FOCUS_ACCENT`, reused under
 * its own name since a tab indicator is a different semantic role even though it happens to
 * share a palette entry. */
export const activeTabIndicatorBorder = "border-focus";
export const activeTabIndicatorText = "text-link";

/** A raw code/text block inside a danger callout (the Mermaid render-error preview): the
 * block's own light background stays `SURFACE`, but in dark mode it reuses the enclosing
 * `CALLOUT_DANGER_BG`/`CALLOUT_DANGER_TEXT` shades rather than `SURFACE`'s, so the block doesn't
 * read as a jarring plain-white/dark-slate rectangle floating inside a rose callout. Genuinely
 * asymmetric (its light and dark sides come from two different roles) — no new contrast check
 * is registered either, since its light half is exactly "primary text on surface" (already
 * checked above) and its dark half is exactly "danger callout text"'s dark side (already
 * checked above). */
export const errorCodeBlockBg = "bg-code-error";
export const errorCodeBlockText = "text-code-error-ink";

/** A highlighted artifact card's accent ring: fixed both schemes, purely decorative (the card
 * also gets a background/border change elsewhere), so no contrast check applies. */
export const highlightRing = "ring-2 ring-quote-accent";

// ---------------------------------------------------------------------------------------------
// Sizing-agnostic composites the components import directly
// ---------------------------------------------------------------------------------------------

/**
 * A 32 px fade at the trailing edge of a horizontally scrolling strip. It is a mask, not a
 * colour: the strip's own content fades to nothing over the last 32 px, whatever surface is
 * behind it, so it carries no palette role and stays correct in both schemes.
 *
 * A strip wears it only while it has somewhere left to scroll. Applied at the end of the scroll
 * it would fade the last item, which nothing brings back into view.
 */
export const scrollFadeTrailing =
  "[mask-image:linear-gradient(to_right,black_calc(100%-32px),transparent)]";

// ---------------------------------------------------------------------------------------------
// Spec block marks: editor decorations (`ProofEditorHandle.setBlockMarks`), never classes written
// into the editor's DOM
// ---------------------------------------------------------------------------------------------

/** A spec block a decision shaped that the decision has changed since: a dashed amber rule down
 *  its leading edge. The rule identifies the state, so it is registered as a UI boundary against
 *  the document's surface and canvas; the block's `title` says what it means. */
export const STALE_BLOCK_BORDER = THEME_COLORS["warning-line"];

/** A spec block that changed since the version the person last read: a faint accent fill behind
 *  the document's own text. */
export const CHANGED_SINCE_READ_BG = THEME_COLORS["callout-info"];
