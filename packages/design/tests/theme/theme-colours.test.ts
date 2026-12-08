import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type ThemeTokenDeclaration,
  themeTokenDeclarations,
} from "@legion/design/checks/built-css-tokens";
import { classStringsOf, type FunctionBranches } from "@legion/design/checks/class-strings";
import { COLOR_FAMILIES } from "@legion/design/checks/raw-color-pattern";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import * as classes from "@legion/design/theme/classes";
import * as shellClasses from "@legion/design/theme/shell-classes";
import * as ts from "typescript";

const SHELL_CLASS_FUNCTION_BRANCHES: FunctionBranches = {
  inputClasses: [
    ["true", shellClasses.inputClasses(true)],
    ["false", shellClasses.inputClasses(false)],
  ] as const,
};

/**
 * The colour tokens of the web app's classes, held to the token tables below from both sides:
 * `styles.css` declares each token with its light value in `@theme` (or `@theme static`, for a
 * token no class names) and its dark value in the dark scheme's `:root`, and `classes.ts` says
 * which swatch each token renders in each scheme (`THEME_COLORS`), which its `ColorPair`
 * constants and so its contrast checks read. `page-colours.test.ts` holds the issue page's own
 * tokens (`--color-page-*`, `--color-icon-rail*`) and `PAGE_COLORS` the same way.
 *
 * The two modules of classes are held to a baseline: every export name each keeps exporting, and
 * for each colour export each colour it draws in each scheme, so a class string drawn through
 * tokens draws its baseline colours. `styles.css`'s own rules are held to the token each one
 * reads, by selector and property, and its dark scheme to token declarations alone.
 */

const THEME_DIR = new URL("../../src/theme", import.meta.url).pathname;

const stylesCss = stylesheetSources(new URL("../../css/theme.css", import.meta.url).pathname)
  .map(({ text }) => text)
  .join("\n");

function collapsed(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

// ------------------------------------------------------------------------------------------
// The token tables.
// ------------------------------------------------------------------------------------------

/** A token, its light value and its dark value; one with no dark value is the same in both. */
type TokenRow = readonly [token: string, light: string, dark?: string];

/** The class-role tokens, each a Tailwind shade in each scheme (`THEME_COLORS`). */
const THEME_TOKENS: readonly TokenRow[] = [
  ["canvas", "slate-50", "slate-950"],
  ["surface", "white", "slate-900"],
  ["surface-recessed", "white", "slate-950"],
  ["surface-muted", "slate-100", "slate-800"],
  ["surface-muted-strong", "slate-200", "slate-700"],
  ["ink-primary", "slate-900", "slate-100"],
  ["ink-secondary", "slate-700", "slate-300"],
  ["ink-muted", "slate-500", "slate-400"],
  ["ink-muted-strong", "slate-600", "slate-400"],
  ["ink-disabled", "slate-400", "slate-600"],
  ["status-pill-ink", "slate-800", "slate-200"],
  ["line", "slate-200", "slate-800"],
  ["line-strong", "slate-300", "slate-700"],
  ["dot-unknown", "slate-400", "slate-500"],
  ["focus", "sky-600", "sky-400"],
  ["accent", "sky-500", "sky-400"],
  ["accent-soft", "sky-400", "sky-300"],
  ["link", "sky-700", "sky-400"],
  ["link-hover", "sky-900", "sky-300"],
  ["filter-active-ink", "sky-700", "sky-300"],
  ["resize-hover", "sky-300", "sky-700"],
  ["callout-info", "sky-50", "sky-950"],
  ["callout-info-line", "sky-200", "sky-900"],
  ["callout-info-title", "sky-950", "sky-300"],
  ["badge-info", "sky-100", "sky-950"],
  ["badge-info-ink", "sky-800", "sky-300"],
  ["badge-info-raised", "sky-100", "sky-900"],
  ["danger", "rose-700", "rose-400"],
  ["danger-hover", "rose-900", "rose-300"],
  ["danger-hover-line", "rose-300", "rose-800"],
  ["callout-danger", "rose-50", "rose-950"],
  ["callout-danger-line", "rose-200", "rose-900"],
  ["callout-danger-title", "rose-950", "rose-300"],
  ["badge-danger", "rose-100", "rose-950"],
  ["badge-danger-ink", "rose-800", "rose-300"],
  ["badge-danger-raised", "rose-100", "rose-900"],
  ["diff-removed-ink", "rose-950", "rose-100"],
  ["dot-danger", "rose-500", "rose-400"],
  ["code-error", "white", "rose-950"],
  ["code-error-ink", "slate-900", "rose-300"],
  ["warning-ink", "amber-800", "amber-300"],
  ["warning-line", "amber-700", "amber-400"],
  ["callout-warning", "amber-50", "amber-950"],
  ["callout-warning-line", "amber-200", "amber-900"],
  ["callout-warning-title", "amber-950", "amber-300"],
  ["badge-warning", "amber-100", "amber-950"],
  ["badge-warning-raised", "amber-100", "amber-900"],
  ["search-hit-ink", "amber-950", "amber-100"],
  ["dot-warning", "amber-500", "amber-400"],
  ["success", "emerald-700", "emerald-400"],
  ["success-hover", "emerald-900", "emerald-300"],
  ["success-strong", "emerald-600", "emerald-400"],
  ["callout-success", "emerald-50", "emerald-950"],
  ["callout-success-line", "emerald-200", "emerald-900"],
  ["callout-success-body", "emerald-800", "emerald-300"],
  ["diff-added", "emerald-100", "emerald-900"],
  ["diff-added-ink", "emerald-950", "emerald-100"],
  ["status-connected", "emerald-100", "emerald-950"],
  ["dot-success", "emerald-500", "emerald-400"],
  ["on-accent", "white"],
  ["primary", "sky-700"],
  ["primary-hover", "sky-800"],
  ["checkbox", "sky-600"],
  ["quote-accent", "sky-400"],
  ["quote-accent-success", "emerald-400"],
  ["backdrop", "slate-950"],
  ["rail", "slate-950"],
  ["rail-raised", "slate-800"],
  ["rail-ink", "slate-100"],
  ["rail-ink-secondary", "slate-300"],
  ["rail-ink-muted", "slate-400"],
  ["rail-accent", "sky-300"],
  ["rail-accent-hover", "sky-200"],
  ["rail-danger", "rose-300"],
  ["rail-badge", "sky-500"],
  ["rail-needs-you", "amber-500"],
];

/** The two class-role tokens no class string names, only a `ColorPair` constant a contrast check
 *  reads; `@theme static` keeps Tailwind from pruning them. */
const STATIC_THEME_TOKENS: ReadonlySet<string> = new Set([
  "callout-danger-title",
  "status-connected",
]);

/** Each exported `ColorPair` constant of `classes.ts` and the class-role token it renders: 75 read
 *  from `THEME_COLORS` and the 6 aliases `PROGRESS_TRACK`, `PROGRESS_FILL`, `BADGE_LOW_BG`,
 *  `BADGE_LOW_TEXT`, `STATUS_OFFLINE_BG` and `STATUS_OFFLINE_TEXT`. */
const COLOR_PAIR_TOKENS: Readonly<Record<string, string>> = {
  ASK_BLOCK_PILL_BLOCKING_BG: "badge-danger-raised",
  ASK_BLOCK_PILL_HIGH_BG: "badge-warning-raised",
  ASK_BLOCK_PILL_MED_BG: "badge-info-raised",
  BADGE_BLOCKING_BG: "badge-danger",
  BADGE_BLOCKING_TEXT: "badge-danger-ink",
  BADGE_HIGH_BG: "badge-warning",
  BADGE_HIGH_TEXT: "warning-ink",
  BADGE_LOW_BG: "surface-muted",
  BADGE_LOW_TEXT: "ink-secondary",
  BADGE_MED_BG: "badge-info",
  BADGE_MED_TEXT: "badge-info-ink",
  BADGE_PRIMARY_BG: "badge-info",
  BADGE_PRIMARY_TEXT: "badge-info-ink",
  BORDER_DEFAULT: "line",
  BORDER_STRONG: "line-strong",
  CALLOUT_DANGER_BG: "callout-danger",
  CALLOUT_DANGER_BORDER: "callout-danger-line",
  CALLOUT_DANGER_TEXT: "callout-danger-title",
  CALLOUT_INFO_BG: "callout-info",
  CALLOUT_INFO_BORDER: "callout-info-line",
  CALLOUT_INFO_TITLE_TEXT: "callout-info-title",
  CALLOUT_SUCCESS_BG: "callout-success",
  CALLOUT_SUCCESS_BODY_TEXT: "callout-success-body",
  CALLOUT_SUCCESS_BORDER: "callout-success-line",
  CALLOUT_SUCCESS_TEXT: "success-hover",
  CALLOUT_SUCCESS_TIMESTAMP_TEXT: "success",
  CALLOUT_WARNING_BG: "callout-warning",
  CALLOUT_WARNING_BORDER: "callout-warning-line",
  CALLOUT_WARNING_TEXT: "callout-warning-title",
  CANVAS: "canvas",
  CARD_HOVER_ACCENT: "accent-soft",
  CHANGED_SINCE_READ_BG: "callout-info",
  CONTROL_HOVER_ACCENT: "accent",
  DANGER_HOVER_BORDER: "danger-hover-line",
  DANGER_HOVER_TEXT: "danger-hover",
  DANGER_TEXT: "danger",
  DECISION_UNSURE_BORDER: "warning-line",
  DECISION_UNSURE_TEXT: "warning-ink",
  DIFF_ADDED_BG: "diff-added",
  DIFF_ADDED_TEXT: "diff-added-ink",
  DIFF_REMOVED_BG: "badge-danger-raised",
  DIFF_REMOVED_TEXT: "diff-removed-ink",
  FOCUS_ACCENT: "focus",
  INLINE_WARNING_TEXT: "warning-ink",
  LINK: "link",
  LINK_HOVER: "link-hover",
  PRIMARY_BUTTON_DISABLED_BG: "line-strong",
  PROGRESS_FILL: "success",
  PROGRESS_FILL_DONE: "success-strong",
  PROGRESS_TRACK: "surface-muted-strong",
  QUOTE_BODY_TEXT: "ink-muted-strong",
  SEARCH_HIT_BG: "badge-warning",
  SEARCH_HIT_TEXT: "search-hit-ink",
  SELECTED_CARD_BG: "callout-info",
  SELECTED_CARD_BORDER: "accent",
  STALE_BLOCK_BORDER: "warning-line",
  STATUS_CONNECTED_BG: "status-connected",
  STATUS_CONNECTED_TEXT: "callout-success-body",
  STATUS_CONNECTING_BG: "badge-warning",
  STATUS_CONNECTING_TEXT: "warning-ink",
  STATUS_OFFLINE_BG: "surface-muted-strong",
  STATUS_OFFLINE_TEXT: "ink-secondary",
  STATUS_PILL_BG: "surface-muted",
  STATUS_PILL_TEXT: "status-pill-ink",
  SUCCESS_HOVER_TEXT: "success-hover",
  SUCCESS_TEXT: "success",
  SUGGESTION_ADDED_BG: "callout-success",
  SUGGESTION_ADDED_TEXT: "callout-success-body",
  SUGGESTION_REMOVED_BG: "callout-danger",
  SUGGESTION_REMOVED_TEXT: "badge-danger-ink",
  SURFACE: "surface",
  SURFACE_MUTED: "surface-muted",
  SURFACE_MUTED_STRONG: "surface-muted-strong",
  SURFACE_RECESSED: "surface-recessed",
  TEXT_DISABLED: "ink-disabled",
  TEXT_MUTED: "ink-muted",
  TEXT_MUTED_ON_SURFACE_MUTED: "ink-muted-strong",
  TEXT_OPTION_DESCRIPTION: "ink-muted-strong",
  TEXT_PRIMARY: "ink-primary",
  TEXT_SECONDARY: "ink-secondary",
  TRUST_WARNING_BORDER: "warning-line",
};

/** The tint tokens: the translucent shadows and the scrim, fixed in both schemes, in `@theme`. */
const TINT_TOKENS: readonly TokenRow[] = [
  ["header-shadow", "rgb(28 25 23 / 0.06)"],
  ["composer-shadow", "rgb(28 25 23 / 0.07)"],
  ["margin-shadow", "rgb(28 25 23 / 0.14)"],
  ["menu-shadow", "rgb(28 25 23 / 0.18)"],
  ["details-scrim", "rgb(28 25 23 / 0.25)"],
  ["contents-shadow", "rgb(0 0 0 / 0.2)"],
  ["sheet-shadow", "rgb(15 23 42 / 0.08)"],
];

// ------------------------------------------------------------------------------------------
// The baseline exports of the two modules of classes.
// ------------------------------------------------------------------------------------------

/** Every export name `shell-classes.ts` keeps exporting: 67. */
const BASE_SHELL_CLASSES_EXPORTS: readonly string[] = [
  "surfaceBg",
  "surfaceMutedBg",
  "skeletonBg",
  "textPrimaryOnCanvas",
  "textSecondaryOnCanvas",
  "textSecondaryOnSurface",
  "textMutedOnSurface",
  "textMutedOnSurfaceMuted",
  "dismissButtonText",
  "disclosureButtonText",
  "textMutedHoverToSecondary",
  "kbdHint",
  "borderDefault",
  "borderStrong",
  "focusVisibleRing",
  "linkText",
  "linkHoverText",
  "dangerText",
  "calloutDangerBorder",
  "calloutDangerBg",
  "calloutWarningBorder",
  "calloutWarningBg",
  "calloutWarningText",
  "badgeBlocking",
  "statusConnecting",
  "primaryButtonBg",
  "primaryButtonHoverBg",
  "primaryButtonEnabledHoverBg",
  "secondaryButtonText",
  "secondaryButtonBorder",
  "secondaryButtonHoverBorder",
  "secondaryButtonDisabledText",
  "inputClasses",
  "secondaryButtonCompact",
  "secondaryButton",
  "railBg",
  "railBorder",
  "railHoverBg",
  "railText",
  "railSecondaryText",
  "railMutedText",
  "railAccentText",
  "railAccentHoverText",
  "railHoverText",
  "railActiveBg",
  "railFocusOverlayBg",
  "railFocusOverlayText",
  "railDangerText",
  "railBadgeBg",
  "railBadgeText",
  "railNeedsYouBadgeBg",
  "railNeedsYouBadgeText",
  "backdrop50",
  "borderTransparent",
  "textTransparent",
  "card",
  "canvasText",
];

/** Every export name `classes.ts` keeps exporting: 244, its two interfaces among them. */
const BASE_CLASSES_EXPORTS: readonly string[] = [
  "ColorPair",
  "ContrastCheck",
  "CONTRAST_CHECKS",
  "CANVAS",
  "SURFACE",
  "SURFACE_MUTED",
  "SURFACE_MUTED_STRONG",
  "SURFACE_RECESSED",
  "surfaceMutedHoverBg",
  "surfaceMutedStrongBg",
  "surfaceRecessedBg",
  "TEXT_PRIMARY",
  "TEXT_SECONDARY",
  "TEXT_MUTED",
  "TEXT_DISABLED",
  "TEXT_MUTED_ON_SURFACE_MUTED",
  "textPrimaryOnSurface",
  "textMutedOnCanvas",
  "textPrimaryOnSurfaceMuted",
  "textSecondaryOnSurfaceMuted",
  "textMutedOnSelectedCard",
  "textSecondaryHoverToPrimary",
  "surfaceMutedDisabledBg",
  "BORDER_DEFAULT",
  "BORDER_STRONG",
  "FOCUS_ACCENT",
  "CARD_HOVER_ACCENT",
  "CONTROL_HOVER_ACCENT",
  "borderStrongHover",
  "focusBorder",
  "focusRing",
  "hasFocusVisibleRing",
  "cardHoverBorder",
  "enabledCardHoverBorder",
  "controlHoverBorder",
  "forcedColorsPressedOutline",
  "LINK",
  "LINK_HOVER",
  "DANGER_TEXT",
  "DANGER_HOVER_TEXT",
  "DANGER_HOVER_BORDER",
  "SUCCESS_TEXT",
  "SUCCESS_HOVER_TEXT",
  "dangerHoverText",
  "dangerHoverBorder",
  "successText",
  "successHoverText",
  "hoverToDangerText",
  "tableFilterActive",
  "tableResizeActive",
  "tableResizeHover",
  "CALLOUT_DANGER_BORDER",
  "CALLOUT_DANGER_BG",
  "CALLOUT_DANGER_TEXT",
  "CALLOUT_WARNING_BORDER",
  "CALLOUT_WARNING_BG",
  "CALLOUT_WARNING_TEXT",
  "CALLOUT_SUCCESS_BORDER",
  "CALLOUT_SUCCESS_BG",
  "CALLOUT_SUCCESS_TEXT",
  "CALLOUT_INFO_BORDER",
  "CALLOUT_INFO_BG",
  "CALLOUT_INFO_TITLE_TEXT",
  "INLINE_WARNING_TEXT",
  "calloutSuccessBorder",
  "calloutSuccessBg",
  "calloutSuccessText",
  "CALLOUT_SUCCESS_BODY_TEXT",
  "CALLOUT_SUCCESS_TIMESTAMP_TEXT",
  "calloutSuccessBodyText",
  "calloutSuccessTimestampText",
  "quoteAccentBorder",
  "successQuoteAccentBorder",
  "QUOTE_BODY_TEXT",
  "quoteBodyText",
  "SELECTED_CARD_BORDER",
  "SELECTED_CARD_BG",
  "TEXT_OPTION_DESCRIPTION",
  "selectedCardBorder",
  "selectedCardBg",
  "textOptionDescription",
  "checkboxAccent",
  "dragHandleBg",
  "textPrimaryOnSuccessCallout",
  "calloutInfoBorder",
  "calloutInfoBg",
  "calloutInfoTitleText",
  "inlineWarningText",
  "PROGRESS_TRACK",
  "PROGRESS_FILL",
  "PROGRESS_FILL_DONE",
  "TRUST_WARNING_BORDER",
  "DECISION_UNSURE_TEXT",
  "DECISION_UNSURE_BORDER",
  "SUGGESTION_ADDED_BG",
  "SUGGESTION_ADDED_TEXT",
  "SUGGESTION_REMOVED_BG",
  "SUGGESTION_REMOVED_TEXT",
  "DIFF_ADDED_BG",
  "DIFF_ADDED_TEXT",
  "DIFF_REMOVED_BG",
  "DIFF_REMOVED_TEXT",
  "SEARCH_HIT_BG",
  "SEARCH_HIT_TEXT",
  "BADGE_BLOCKING_BG",
  "BADGE_BLOCKING_TEXT",
  "BADGE_HIGH_BG",
  "BADGE_HIGH_TEXT",
  "BADGE_MED_BG",
  "BADGE_MED_TEXT",
  "BADGE_LOW_BG",
  "BADGE_LOW_TEXT",
  "BADGE_PRIMARY_BG",
  "BADGE_PRIMARY_TEXT",
  "badgeHigh",
  "badgeMed",
  "badgeLow",
  "badgePrimary",
  "priorityBadge",
  "askUrgencyBlockingBorder",
  "askUrgencyHighBorder",
  "askUrgencyMedBorder",
  "askUrgencyLowBorder",
  "askUrgencyAccent",
  "ASK_BLOCK_PILL_BLOCKING_BG",
  "ASK_BLOCK_PILL_HIGH_BG",
  "ASK_BLOCK_PILL_MED_BG",
  "askBlockPill",
  "STATUS_PILL_BG",
  "STATUS_PILL_TEXT",
  "statusPill",
  "statusPillDot",
  "approvalPill",
  "STATUS_CONNECTED_BG",
  "STATUS_CONNECTED_TEXT",
  "STATUS_CONNECTING_BG",
  "STATUS_CONNECTING_TEXT",
  "STATUS_OFFLINE_BG",
  "STATUS_OFFLINE_TEXT",
  "connectionDotConnected",
  "connectionDotConnecting",
  "connectionDotOffline",
  "connectionDotFailed",
  "PRIMARY_BUTTON_DISABLED_BG",
  "primaryButtonDisabled",
  "primaryButton",
  "growingField",
  "backdrop40",
  "bgTransparent",
  "activeTabIndicatorBorder",
  "activeTabIndicatorText",
  "errorCodeBlockBg",
  "errorCodeBlockText",
  "highlightRing",
  "scrollFadeTrailing",
  "STALE_BLOCK_BORDER",
  "CHANGED_SINCE_READ_BG",
];

/**
 * What each colour export of the two modules draws, one entry per colour utility group: its
 * variants (less `dark:`), its property, its light and dark swatch, and its alpha, as
 * `variants:property=light/dark@alpha`, the form `colourEntries` below reads an export's class
 * string into. `detailsBackdrop25`'s scrim is written as the tint token holding its value,
 * `details-scrim`.
 */
const BASE_COLOUR_ENTRIES: Readonly<Record<string, readonly string[]>> = {
  "shell-classes.ts › backdrop50": ["bg=slate-950/slate-950@50"],
  "shell-classes.ts › badgeBlocking.bg": ["bg=rose-100/rose-950"],
  "shell-classes.ts › badgeBlocking.text": ["text=rose-800/rose-300"],
  "shell-classes.ts › borderDefault": ["border=slate-200/slate-800"],
  "shell-classes.ts › borderStrong": ["border=slate-300/slate-700"],
  "shell-classes.ts › borderTransparent": ["border=transparent/transparent"],
  "shell-classes.ts › calloutDangerBg": ["bg=rose-50/rose-950"],
  "shell-classes.ts › calloutDangerBorder": ["border=rose-200/rose-900"],
  "shell-classes.ts › calloutWarningBg": ["bg=amber-50/amber-950"],
  "shell-classes.ts › calloutWarningBorder": ["border=amber-200/amber-900"],
  "shell-classes.ts › calloutWarningText": ["text=amber-950/amber-300"],
  "shell-classes.ts › canvasText": ["bg=slate-50/slate-950", "text=slate-900/slate-100"],
  "shell-classes.ts › card": ["bg=white/slate-900", "border=slate-200/slate-800"],
  "shell-classes.ts › dangerText": ["text=rose-700/rose-400"],
  "shell-classes.ts › disclosureButtonText": [
    "hover:text=slate-700/slate-300",
    "text=slate-400/slate-600",
  ],
  "shell-classes.ts › dismissButtonText": [
    "hover:text=slate-900/slate-100",
    "text=slate-700/slate-300",
  ],
  "shell-classes.ts › focusVisibleRing": ["focus-visible:ring=sky-600/sky-400"],
  "shell-classes.ts › inputClasses(true)": [
    "bg=white/slate-950",
    "border=slate-300/slate-700",
    "focus:border=sky-600/sky-400",
  ],
  "shell-classes.ts › inputClasses(false)": [
    "bg=white/slate-900",
    "border=slate-300/slate-700",
    "focus:border=sky-600/sky-400",
  ],
  "shell-classes.ts › kbdHint": ["bg=slate-100/slate-800", "text=slate-600/slate-400"],
  "shell-classes.ts › linkHoverText": ["hover:text=sky-900/sky-300"],
  "shell-classes.ts › linkText": ["text=sky-700/sky-400"],
  "shell-classes.ts › primaryButtonBg": ["bg=sky-700/sky-700", "text=white/white"],
  "shell-classes.ts › primaryButtonEnabledHoverBg": ["not-refused:hover:bg=sky-800/sky-800"],
  "shell-classes.ts › primaryButtonHoverBg": ["hover:bg=sky-800/sky-800"],
  "shell-classes.ts › railAccentHoverText": ["hover:text=sky-200/sky-200"],
  "shell-classes.ts › railAccentText": ["text=sky-300/sky-300"],
  "shell-classes.ts › railActiveBg": ["bg=slate-800/slate-800"],
  "shell-classes.ts › railBadgeBg": ["bg=sky-500/sky-500"],
  "shell-classes.ts › railBadgeText": ["text=slate-950/slate-950"],
  "shell-classes.ts › railBg": ["bg=slate-950/slate-950"],
  "shell-classes.ts › railBorder": ["border=slate-800/slate-800"],
  "shell-classes.ts › railDangerText": ["text=rose-300/rose-300"],
  "shell-classes.ts › railFocusOverlayBg": ["focus:bg=slate-950/slate-950"],
  "shell-classes.ts › railFocusOverlayText": ["focus:text=slate-100/slate-100"],
  "shell-classes.ts › railHoverBg": ["hover:bg=slate-800/slate-800"],
  "shell-classes.ts › railHoverText": ["hover:text=slate-100/slate-100"],
  "shell-classes.ts › railMutedText": ["text=slate-400/slate-400"],
  "shell-classes.ts › railNeedsYouBadgeBg": ["bg=amber-500/amber-500"],
  "shell-classes.ts › railNeedsYouBadgeText": ["text=slate-950/slate-950"],
  "shell-classes.ts › railSecondaryText": ["text=slate-300/slate-300"],
  "shell-classes.ts › railText": ["text=slate-100/slate-100"],
  "shell-classes.ts › secondaryButton": [
    "border=slate-300/slate-700",
    "not-refused:hover:border=sky-500/sky-400",
    "refused:text=slate-400/slate-600",
    "text=slate-700/slate-300",
  ],
  "shell-classes.ts › secondaryButtonBorder": ["border=slate-300/slate-700"],
  "shell-classes.ts › secondaryButtonCompact": [
    "border=slate-300/slate-700",
    "not-refused:hover:border=sky-500/sky-400",
    "refused:text=slate-400/slate-600",
    "text=slate-700/slate-300",
  ],
  "shell-classes.ts › secondaryButtonDisabledText": ["refused:text=slate-400/slate-600"],
  "shell-classes.ts › secondaryButtonHoverBorder": ["not-refused:hover:border=sky-500/sky-400"],
  "shell-classes.ts › secondaryButtonText": ["text=slate-700/slate-300"],
  "shell-classes.ts › skeletonBg": ["bg=slate-100/slate-800"],
  "shell-classes.ts › statusConnecting.bg": ["bg=amber-100/amber-950"],
  "shell-classes.ts › statusConnecting.text": ["text=amber-800/amber-300"],
  "shell-classes.ts › surfaceBg": ["bg=white/slate-900"],
  "shell-classes.ts › surfaceMutedBg": ["bg=slate-100/slate-800"],
  "shell-classes.ts › textMutedHoverToSecondary": [
    "hover:text=slate-700/slate-300",
    "text=slate-500/slate-400",
  ],
  "shell-classes.ts › textMutedOnSurface": ["text=slate-500/slate-400"],
  "shell-classes.ts › textMutedOnSurfaceMuted": ["text=slate-600/slate-400"],
  "shell-classes.ts › textPrimaryOnCanvas": ["text=slate-900/slate-100"],
  "shell-classes.ts › textSecondaryOnCanvas": ["text=slate-700/slate-300"],
  "shell-classes.ts › textSecondaryOnSurface": ["text=slate-700/slate-300"],
  "shell-classes.ts › textTransparent": ["text=transparent/transparent"],
  "classes.ts › activeTabIndicatorBorder": ["border=sky-600/sky-400"],
  "classes.ts › activeTabIndicatorText": ["text=sky-700/sky-400"],
  "classes.ts › approvalPill.approved": [
    "border=emerald-700/emerald-400",
    "text=emerald-700/emerald-400",
  ],
  "classes.ts › approvalPill.awaiting": ["border=amber-700/amber-400", "text=amber-800/amber-300"],
  "classes.ts › approvalPill.changes_requested": [
    "border=rose-700/rose-400",
    "text=rose-700/rose-400",
  ],
  "classes.ts › approvalPill.draft": ["border=slate-300/slate-700", "text=slate-700/slate-300"],
  "classes.ts › approvalPill.stale": ["border=amber-700/amber-400", "text=amber-800/amber-300"],
  "classes.ts › askBlockPill.blocking.bg": ["bg=rose-100/rose-900"],
  "classes.ts › askBlockPill.blocking.text": ["text=rose-800/rose-300"],
  "classes.ts › askBlockPill.high.bg": ["bg=amber-100/amber-900"],
  "classes.ts › askBlockPill.high.text": ["text=amber-800/amber-300"],
  "classes.ts › askBlockPill.low.bg": ["bg=slate-100/slate-800"],
  "classes.ts › askBlockPill.low.text": ["text=slate-700/slate-300"],
  "classes.ts › askBlockPill.med.bg": ["bg=sky-100/sky-900"],
  "classes.ts › askBlockPill.med.text": ["text=sky-800/sky-300"],
  "classes.ts › askUrgencyAccent.blocking": ["border-l=rose-500/rose-400"],
  "classes.ts › askUrgencyAccent.high": ["border-l=amber-500/amber-400"],
  "classes.ts › askUrgencyAccent.low": ["border-l=slate-400/slate-600"],
  "classes.ts › askUrgencyAccent.med": ["border-l=sky-500/sky-400"],
  "classes.ts › askUrgencyBlockingBorder": ["border-l=rose-500/rose-400"],
  "classes.ts › askUrgencyHighBorder": ["border-l=amber-500/amber-400"],
  "classes.ts › askUrgencyLowBorder": ["border-l=slate-400/slate-600"],
  "classes.ts › askUrgencyMedBorder": ["border-l=sky-500/sky-400"],
  "classes.ts › backdrop40": ["bg=slate-950/slate-950@40"],
  "classes.ts › badgeHigh.bg": ["bg=amber-100/amber-950"],
  "classes.ts › badgeHigh.text": ["text=amber-800/amber-300"],
  "classes.ts › badgeLow.bg": ["bg=slate-100/slate-800"],
  "classes.ts › badgeLow.text": ["text=slate-700/slate-300"],
  "classes.ts › badgeMed.bg": ["bg=sky-100/sky-950"],
  "classes.ts › badgeMed.text": ["text=sky-800/sky-300"],
  "classes.ts › badgePrimary.bg": ["bg=sky-100/sky-950"],
  "classes.ts › badgePrimary.text": ["text=sky-800/sky-300"],
  "classes.ts › bgTransparent": ["bg=transparent/transparent"],
  "classes.ts › borderStrongHover": ["hover:border=slate-300/slate-700"],
  "classes.ts › calloutInfoBg": ["bg=sky-50/sky-950"],
  "classes.ts › calloutInfoBorder": ["border=sky-200/sky-900"],
  "classes.ts › calloutInfoTitleText": ["text=sky-950/sky-300"],
  "classes.ts › calloutSuccessBg": ["bg=emerald-50/emerald-950"],
  "classes.ts › calloutSuccessBodyText": ["text=emerald-800/emerald-300"],
  "classes.ts › calloutSuccessBorder": ["border=emerald-200/emerald-900"],
  "classes.ts › calloutSuccessText": ["text=emerald-900/emerald-300"],
  "classes.ts › calloutSuccessTimestampText": ["text=emerald-700/emerald-400"],
  "classes.ts › cardHoverBorder": ["hover:border=sky-400/sky-300"],
  "classes.ts › checkboxAccent": ["text=sky-600/sky-600"],
  "classes.ts › connectionDotConnected": ["bg=emerald-500/emerald-400"],
  "classes.ts › connectionDotConnecting": ["bg=amber-500/amber-400"],
  "classes.ts › connectionDotFailed": ["bg=rose-500/rose-400"],
  "classes.ts › connectionDotOffline": ["bg=slate-400/slate-500"],
  "classes.ts › controlHoverBorder": ["hover:border=sky-500/sky-400"],
  "classes.ts › dangerHoverBorder": ["hover:border=rose-300/rose-800"],
  "classes.ts › dangerHoverText": ["hover:text=rose-900/rose-300"],
  "classes.ts › dragHandleBg": ["bg=slate-300/slate-700"],
  "classes.ts › enabledCardHoverBorder": ["not-refused:hover:border=sky-400/sky-300"],
  "classes.ts › errorCodeBlockBg": ["bg=white/rose-950"],
  "classes.ts › errorCodeBlockText": ["text=slate-900/rose-300"],
  "classes.ts › focusBorder": ["focus:border=sky-600/sky-400"],
  "classes.ts › focusRing": ["focus:ring=sky-600/sky-400"],
  "classes.ts › forcedColorsPressedOutline": [
    "forced-colors:aria-pressed:outline=CanvasText/CanvasText",
  ],
  "classes.ts › hasFocusVisibleRing": ["has-focus-visible:ring=sky-600/sky-400"],
  "classes.ts › highlightRing": ["ring=sky-400/sky-400"],
  "classes.ts › hoverToDangerText": ["hover:text=rose-700/rose-400"],
  "classes.ts › inlineWarningText": ["text=amber-800/amber-300"],
  "classes.ts › primaryButton": [
    "bg=sky-700/sky-700",
    "not-refused:hover:bg=sky-800/sky-800",
    "refused:bg=slate-300/slate-700",
    "refused:text=slate-700/slate-300",
    "text=white/white",
  ],
  "classes.ts › primaryButtonDisabled": [
    "refused:bg=slate-300/slate-700",
    "refused:text=slate-700/slate-300",
  ],
  "classes.ts › quoteAccentBorder": ["border=sky-400/sky-400"],
  "classes.ts › quoteBodyText": ["text=slate-600/slate-400"],
  "classes.ts › selectedCardBg": ["bg=sky-50/sky-950"],
  "classes.ts › selectedCardBorder": ["border=sky-500/sky-400"],
  "classes.ts › statusPill.bg": ["bg=slate-100/slate-800"],
  "classes.ts › statusPill.text": ["text=slate-800/slate-200"],
  "classes.ts › statusPillDot": ["bg=slate-500/slate-400"],
  "classes.ts › successHoverText": ["hover:text=emerald-900/emerald-300"],
  "classes.ts › successQuoteAccentBorder": ["border=emerald-400/emerald-400"],
  "classes.ts › successText": ["text=emerald-700/emerald-400"],
  "classes.ts › surfaceMutedDisabledBg": ["disabled:bg=slate-100/slate-800"],
  "classes.ts › surfaceMutedHoverBg": ["hover:bg=slate-100/slate-800"],
  "classes.ts › surfaceMutedStrongBg": ["bg=slate-200/slate-700"],
  "classes.ts › surfaceRecessedBg": ["bg=white/slate-950"],
  "classes.ts › tableFilterActive": ["bg=sky-100/sky-900", "text=sky-700/sky-300"],
  "classes.ts › tableResizeActive": ["bg=sky-500/sky-400"],
  "classes.ts › tableResizeHover": ["hover:bg=sky-300/sky-700"],
  "classes.ts › textMutedOnCanvas": ["text=slate-500/slate-400"],
  "classes.ts › textMutedOnSelectedCard": ["text=slate-600/slate-400"],
  "classes.ts › textOptionDescription": ["text=slate-600/slate-400"],
  "classes.ts › textPrimaryOnSuccessCallout": ["text=slate-900/slate-100"],
  "classes.ts › textPrimaryOnSurface": ["text=slate-900/slate-100"],
  "classes.ts › textPrimaryOnSurfaceMuted": ["text=slate-900/slate-100"],
  "classes.ts › textSecondaryHoverToPrimary": [
    "hover:text=slate-900/slate-100",
    "text=slate-700/slate-300",
  ],
  "classes.ts › textSecondaryOnSurfaceMuted": ["text=slate-700/slate-300"],
};

type TokenBlock = ThemeTokenDeclaration["block"];

type LightBlock = Exclude<TokenBlock, "dark :root">;

/** Each `--color-*` declaration of a top-level `@theme` or `@theme static` block, and of the
 *  `:root` of a top-level dark-scheme block, in the order written, its value collapsed. */
const TOKEN_DECLARATIONS: readonly ThemeTokenDeclaration[] = themeTokenDeclarations(stylesCss).map(
  (declaration) => ({ ...declaration, value: collapsed(declaration.value) })
);

/** The block `styles.css` declares the class-role token `token`'s light value in. */
function themeBlockOf(token: string): LightBlock {
  return STATIC_THEME_TOKENS.has(token) ? "@theme static" : "@theme";
}

/**
 * One line for each way `styles.css` differs from `--color-<token>: <light>` declared once in
 * `block`, and `--color-<token>: <dark>` declared once in the dark scheme's `:root`, or not there
 * at all for a token with no dark value.
 */
function tokenProblems(
  token: string,
  block: LightBlock,
  light: string,
  dark: string | undefined
): string[] {
  const name = `--color-${token}`;
  const problems: string[] = [];
  const lights = TOKEN_DECLARATIONS.filter(
    (one) => one.property === name && one.block !== "dark :root"
  );
  const darks = TOKEN_DECLARATIONS.filter(
    (one) => one.property === name && one.block === "dark :root"
  );
  const [first] = lights;
  if (first === undefined) {
    problems.push(`${name}: no light declaration, the table has ${light} in ${block}`);
  } else if (lights.length > 1) {
    problems.push(
      `${name}: declared ${lights.length} times (${lights.map((one) => `${one.value} in ${one.block}`).join(", ")}), the table has ${light} in ${block}`
    );
  } else if (first.block !== block || first.value !== light) {
    problems.push(`${name}: ${first.value} in ${first.block}, the table has ${light} in ${block}`);
  }
  if (dark === undefined) {
    if (darks.length > 0) {
      problems.push(
        `${name} (dark): ${darks.map(({ value }) => value).join(", ")}, the table has no dark value for it`
      );
    }
  } else if (darks.length !== 1 || darks[0]?.value !== dark) {
    const found = darks.length === 0 ? "missing" : darks.map(({ value }) => value).join(", ");
    problems.push(`${name} (dark): ${found}, the table has ${dark}`);
  }
  return problems;
}

/** A class-role token's problems: it names its Tailwind shade as `var(--color-<shade>)`. */
function themeTokenProblems([token, light, dark]: TokenRow): string[] {
  const block = themeBlockOf(token);
  const darkValue = dark === undefined ? undefined : `var(--color-${dark})`;
  return tokenProblems(token, block, `var(--color-${light})`, darkValue);
}

// ------------------------------------------------------------------------------------------
// Reading `classes.ts`'s colour tables.
// ------------------------------------------------------------------------------------------

interface SwatchNames {
  readonly dark: string;
  readonly light: string;
}

/** The swatch names of a `ColorPair`, or `undefined` for anything else. */
function swatchNames(value: unknown): SwatchNames | undefined {
  if (typeof value !== "object" || value === null || !("light" in value) || !("dark" in value)) {
    return undefined;
  }
  const name = (swatch: unknown): unknown =>
    typeof swatch === "object" && swatch !== null && "name" in swatch ? swatch.name : undefined;
  const light = name(value.light);
  const dark = name(value.dark);
  return typeof light === "string" && typeof dark === "string" ? { dark, light } : undefined;
}

/** `THEME_COLORS` of `classes.ts`: each class-role token's swatch names in each scheme. */
const THEME_COLOR_NAMES: ReadonlyMap<string, SwatchNames> = new Map(
  Object.entries(classes.THEME_COLORS).map(([token, pair]) => [
    token,
    { dark: pair.dark.name, light: pair.light.name },
  ])
);

/** `THEME_TINTS` of `classes.ts`: the tint tokens a class names, which no swatch renders. */
const THEME_TINT_NAMES: ReadonlySet<string> = new Set<string>(classes.THEME_TINTS);

const PAGE_COLOR_NAMES: ReadonlyMap<string, SwatchNames> = new Map();

// ------------------------------------------------------------------------------------------
// Reading the colours of a class string.
// ------------------------------------------------------------------------------------------

/** The prefixes of Tailwind's colour utilities, the longer of two that share a start first. */
const COLOUR_PREFIXES: readonly string[] = [
  "border-x",
  "border-y",
  "border-s",
  "border-e",
  "border-t",
  "border-r",
  "border-b",
  "border-l",
  "border",
  "ring-offset",
  "inset-ring",
  "ring",
  "inset-shadow",
  "drop-shadow",
  "text-shadow",
  "shadow",
  "outline",
  "divide",
  "placeholder",
  "decoration",
  "caret",
  "accent",
  "fill",
  "stroke",
  "from",
  "via",
  "to",
  "bg",
  "text",
];

const SHADOW_PREFIXES: ReadonlySet<string> = new Set([
  "shadow",
  "inset-shadow",
  "drop-shadow",
  "text-shadow",
]);

/** The values a colour prefix takes that are no colour, by prefix: a width, a style, a size. */
const NON_COLOUR_VALUES: Readonly<Record<string, RegExp>> = {
  bg: /^(?:none|fixed|local|scroll|auto|cover|contain|center|top|bottom|left|right|(?:left|right)-(?:top|bottom)|repeat(?:-x|-y|-round|-space)?|no-repeat|clip-(?:border|padding|content|text)|origin-(?:border|padding|content)|blend-[a-z-]+|linear-.+|radial(?:-.+)?|conic(?:-.+)?)$/,
  border: /^(?:solid|dashed|dotted|double|hidden|none|collapse|separate|spacing-.+|[xysetrbl])$/,
  decoration: /^(?:solid|double|dotted|dashed|wavy|auto|from-font|clone|slice)$/,
  divide: /^(?:[xy](?:-reverse|-\d+)?|solid|dashed|dotted|double|none)$/,
  fill: /^none$/,
  from: /^\d+%$/,
  outline: /^(?:none|hidden|solid|dashed|dotted|double|offset-.+)$/,
  ring: /^inset$/,
  shadow: /^(?:2xs|xs|sm|md|lg|xl|2xl|none|inner)$/,
  stroke: /^none$/,
  text: /^(?:xs|sm|base|lg|xl|[2-9]xl|left|center|right|justify|start|end|wrap|nowrap|balance|pretty|ellipsis|clip)$/,
  to: /^\d+%$/,
  via: /^\d+%$/,
};

/** A bracketed value that names a colour: a hex value, a colour function or Tailwind's `color:`
 *  hint (`raw-color-pattern.ts`'s rule). */
const ARBITRARY_COLOUR =
  /^\[(?:#|color:|(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark|device-cmyk|contrast-color)\()/i;

const PALETTE_SHADE = new RegExp(`^(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black)$`);

/** CSS Color 4's system colours, which name the colour the browser draws in forced colours. */
const SYSTEM_COLOURS: ReadonlySet<string> = new Set([
  "accentcolor",
  "accentcolortext",
  "activetext",
  "buttonborder",
  "buttonface",
  "buttontext",
  "canvas",
  "canvastext",
  "field",
  "fieldtext",
  "graytext",
  "highlight",
  "highlighttext",
  "linktext",
  "mark",
  "marktext",
  "selecteditem",
  "selecteditemtext",
  "visitedtext",
]);

/** How a colour value resolves: through a table of `classes.ts`, `token` naming its `THEME_COLORS`
 *  or `THEME_TINTS` key, or as a colour keyword the theme allows; or not, as a palette shade or a
 *  literal does. */
interface Resolution extends SwatchNames {
  readonly resolved: boolean;
  readonly token?: string;
}

interface ColourTables {
  readonly page: ReadonlyMap<string, SwatchNames>;
  readonly theme: ReadonlyMap<string, SwatchNames>;
  readonly tints: ReadonlySet<string>;
}

/** The colour `value` names after a colour prefix, or `undefined` where it names none. */
function resolveColour(
  prefix: string,
  value: string,
  tables: ColourTables
): Resolution | undefined {
  const theme = tables.theme.get(value);
  if (theme !== undefined) return { ...theme, resolved: true, token: value };
  const page = tables.page.get(value);
  if (page !== undefined) return { ...page, resolved: true };
  if (tables.tints.has(value)) return { dark: value, light: value, resolved: true, token: value };
  if (/^(?:transparent|current|inherit)$/.test(value)) {
    return { dark: value, light: value, resolved: true };
  }
  const keyword = /^\[([a-z][a-z-]*)\]$/i.exec(value)?.[1];
  if (keyword !== undefined && SYSTEM_COLOURS.has(keyword.toLowerCase())) {
    return { dark: keyword, light: keyword, resolved: true };
  }
  const literal =
    PALETTE_SHADE.test(value) ||
    ARBITRARY_COLOUR.test(value) ||
    value.startsWith("(color:") ||
    (keyword !== undefined && Bun.color(keyword, "hex") !== null) ||
    (!SHADOW_PREFIXES.has(prefix) && (value.startsWith("(--") || value.startsWith("[var(--")));
  return literal ? { dark: value, light: value, resolved: false } : undefined;
}

/** `token` split into its variants and its utility, at each `:` outside brackets and parentheses. */
function variantsOf(token: string): { utility: string; variants: string[] } {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let at = 0; at < token.length; at++) {
    const char = token[at];
    if (char === "[" || char === "(") depth++;
    else if (char === "]" || char === ")") depth--;
    else if (char === ":" && depth === 0) {
      parts.push(token.slice(start, at));
      start = at + 1;
    }
  }
  return { utility: token.slice(start), variants: parts };
}

/** A value and its alpha (`slate-950/50`), the alpha after a `/` outside brackets. */
function alphaOf(value: string): { alpha: string; value: string } {
  const opening = value[0];
  const close =
    opening === "[" ? value.lastIndexOf("]") : opening === "(" ? value.lastIndexOf(")") : -1;
  const slash = value.indexOf("/", close + 1);
  return slash === -1
    ? { alpha: "", value }
    : { alpha: value.slice(slash + 1), value: value.slice(0, slash) };
}

/** What a colour-prefixed utility is: a colour, a value that is none (a width, a style, a size,
 *  a bracketed length or image), or neither, which a check that must read every colour refuses
 *  rather than passes over. */
type UtilityReading =
  | {
      readonly alpha: string;
      readonly kind: "colour";
      readonly property: string;
      readonly resolution: Resolution;
    }
  | { readonly kind: "none" }
  | { readonly kind: "unknown" };

function readUtility(utility: string, tables: ColourTables): UtilityReading {
  const bare = utility.replace(/^!|!$/g, "").replace(/^-/, "");
  const candidates = COLOUR_PREFIXES.filter((prefix) => bare.startsWith(`${prefix}-`));
  for (const prefix of candidates) {
    const { alpha, value } = alphaOf(bare.slice(prefix.length + 1));
    const resolution = resolveColour(prefix, value, tables);
    if (resolution !== undefined) return { alpha, kind: "colour", property: prefix, resolution };
  }
  const isNone = (prefix: string): boolean => {
    const value = bare.slice(prefix.length + 1);
    const group = prefix.startsWith("border")
      ? "border"
      : SHADOW_PREFIXES.has(prefix)
        ? "shadow"
        : prefix.replace("-offset", "");
    return (
      /^\d+(?:\.\d+)?$/.test(value) ||
      value.startsWith("[") ||
      value.startsWith("(") ||
      (NON_COLOUR_VALUES[group]?.test(value) ?? false)
    );
  };
  return candidates.length === 0 || candidates.some(isNone)
    ? { kind: "none" }
    : { kind: "unknown" };
}

/**
 * The colours of one class string: one entry per variant chain (less `dark:`) and property, with
 * the swatch it draws in each scheme (a `dark:` utility's own, else the one a token carries for
 * the dark scheme) and its alpha; each utility that names no colour of the tables; and each
 * `THEME_COLORS` or `THEME_TINTS` token it reads.
 */
function colourEntries(
  classString: string,
  tables: ColourTables
): { entries: string[]; tokens: string[]; unresolved: string[] } {
  const groups = new Map<
    string,
    { alphas: Set<string>; dark: string[]; light: string[]; lightDark: string[] }
  >();
  const tokens: string[] = [];
  const unresolved: string[] = [];
  for (const token of classString.split(/\s+/).filter(Boolean)) {
    const { utility, variants } = variantsOf(token);
    const reading = readUtility(utility, tables);
    if (reading.kind === "none") continue;
    if (reading.kind === "unknown") {
      unresolved.push(token);
      continue;
    }
    const { alpha, property, resolution } = reading;
    if (!resolution.resolved) unresolved.push(token);
    if (resolution.token !== undefined) tokens.push(resolution.token);
    const important = /^!|!$/.test(utility) ? "!" : "";
    const chain = variants.filter((variant) => variant !== "dark");
    const key = `${[...chain, property].join(":")}${important}`;
    const group = groups.get(key) ?? { alphas: new Set(), dark: [], light: [], lightDark: [] };
    groups.set(key, group);
    if (alpha !== "") group.alphas.add(alpha);
    if (variants.includes("dark")) {
      group.dark.push(resolution.dark);
    } else {
      group.light.push(resolution.light);
      group.lightDark.push(resolution.dark);
    }
  }
  const entries = [...groups].map(([key, { alphas, dark, light, lightDark }]) => {
    const alpha = alphas.size === 0 ? "" : `@${[...alphas].join("|")}`;
    const darkNames = dark.length > 0 ? dark : lightDark;
    return `${key}=${light.join("+") || "(none)"}/${darkNames.join("+")}${alpha}`;
  });
  return { entries: entries.sort(), tokens, unresolved };
}

/** Each module of classes, and the branches its function exports are read with. */
const MODULES = [
  ["shell-classes.ts", shellClasses, SHELL_CLASS_FUNCTION_BRANCHES],
  ["classes.ts", classes, undefined],
] as const;

/** Every class string of every export of the two modules of classes, by its path
 *  (`classStringsOf`). */
function exportClassStrings(): [path: string, classes: string][] {
  return MODULES.flatMap(([file, module, branches]) =>
    classStringsOf(module, branches).map(([path, value]): [string, string] => [
      `${file} › ${path}`,
      value,
    ])
  );
}

/** A problem for each function export of the two modules of classes with no branches pinned to
 *  read it, whose class strings `exportClassStrings` cannot read. */
function unpinnedFunctionExports(): string[] {
  return MODULES.flatMap(([file, module, branches]) =>
    Object.entries(module)
      .filter(
        ([name, value]) =>
          typeof value === "function" &&
          name !== "pair" &&
          name !== "registerText" &&
          branches?.[name] === undefined
      )
      .map(([name]) => `${file} › ${name}: a function export with no branches pinned to read it`)
  );
}

// ------------------------------------------------------------------------------------------
// The export names of a module, read from its syntax tree.
// ------------------------------------------------------------------------------------------

function bindingNames(name: ts.BindingName): string[] {
  if (ts.isIdentifier(name)) return [name.text];
  return name.elements.flatMap((element) =>
    ts.isOmittedExpression(element) ? [] : bindingNames(element.name)
  );
}

/** Each name `fileName` exports: its exported variables, functions, classes, interfaces, types
 *  and enums, and each name an `export { … }` declaration names. */
function exportedNames(fileName: string): Set<string> {
  const file = ts.createSourceFile(
    fileName,
    readFileSync(join(THEME_DIR, fileName), "utf8"),
    ts.ScriptTarget.Latest
  );
  const names = new Set<string>();
  for (const statement of file.statements) {
    if (ts.isExportDeclaration(statement)) {
      const clause = statement.exportClause;
      if (clause !== undefined && ts.isNamedExports(clause)) {
        for (const element of clause.elements) names.add(element.name.text);
      } else if (clause !== undefined) {
        names.add(clause.name.text);
      }
      continue;
    }
    const exported =
      ts.canHaveModifiers(statement) &&
      (ts.getModifiers(statement) ?? []).some(({ kind }) => kind === ts.SyntaxKind.ExportKeyword);
    if (!exported) continue;
    if (ts.isVariableStatement(statement)) {
      for (const { name } of statement.declarationList.declarations) {
        for (const one of bindingNames(name)) names.add(one);
      }
    } else if (
      (ts.isFunctionDeclaration(statement) ||
        ts.isClassDeclaration(statement) ||
        ts.isInterfaceDeclaration(statement) ||
        ts.isTypeAliasDeclaration(statement) ||
        ts.isEnumDeclaration(statement)) &&
      statement.name !== undefined
    ) {
      names.add(statement.name.text);
    }
  }
  return names;
}

describe("the colour tokens of the web app's classes", () => {
  test("preserves every baseline export name of classes.ts and shell-classes.ts (values, functions, types, interfaces, and re-exports)", () => {
    const problems: string[] = [];
    for (const [file, base] of [
      ["shell-classes.ts", BASE_SHELL_CLASSES_EXPORTS],
      ["classes.ts", BASE_CLASSES_EXPORTS],
    ] as const) {
      const names = exportedNames(file);
      for (const name of base) {
        if (!names.has(name)) problems.push(`${file}: ${name} is no longer exported`);
      }
    }
    console.log(
      `baseline export names checked: ${BASE_SHELL_CLASSES_EXPORTS.length} of shell-classes.ts, ${BASE_CLASSES_EXPORTS.length} of classes.ts`
    );
    expect(problems).toEqual([]);
  });

  test("every THEME_COLORS token matches styles.css light and dark declarations", () => {
    // 62 class-role tokens that switch with the scheme, 28 fixed in both.
    expect(THEME_TOKENS.filter(([, , dark]) => dark !== undefined)).toHaveLength(59);
    expect(THEME_TOKENS).toHaveLength(76);
    const problems: string[] = [];
    for (const row of THEME_TOKENS) {
      const [token, light, dark = light] = row;
      const pair = THEME_COLOR_NAMES.get(token);
      if (pair === undefined) {
        problems.push(`THEME_COLORS has no "${token}", the table has ${light}/${dark}`);
      } else if (pair.light !== light || pair.dark !== dark) {
        problems.push(
          `THEME_COLORS["${token}"] is ${pair.light}/${pair.dark}, the table has ${light}/${dark}`
        );
      }
      problems.push(...themeTokenProblems(row));
    }
    const tokens = new Set(THEME_TOKENS.map(([token]) => token));
    for (const token of THEME_COLOR_NAMES.keys()) {
      if (!tokens.has(token))
        problems.push(`THEME_COLORS has "${token}", which the table has no row for`);
    }
    expect(problems).toEqual([]);
  });

  test("every exported ColorPair constant in classes.ts derives from THEME_COLORS and matches styles.css light and dark declarations", () => {
    const rows = new Map(THEME_TOKENS.map((row) => [row[0], row] as const));
    const problems: string[] = [];
    for (const [constant, token] of Object.entries(COLOR_PAIR_TOKENS)) {
      const row = rows.get(token);
      if (row === undefined) {
        problems.push(`${constant}: pinned to ${token}, which the class-role table has no row for`);
        continue;
      }
      const names = swatchNames(Reflect.get(classes, constant));
      if (names === undefined) {
        problems.push(`${constant}: classes.ts exports no colour pair of that name`);
        continue;
      }
      const [, light, dark = light] = row;
      if (names.light !== light || names.dark !== dark) {
        problems.push(
          `${constant} is ${names.light}/${names.dark}, its token ${token} is ${light}/${dark}`
        );
      }
      const pair = THEME_COLOR_NAMES.get(token);
      if (pair === undefined) {
        problems.push(`${constant}: THEME_COLORS has no "${token}"`);
      } else if (pair.light !== names.light || pair.dark !== names.dark) {
        problems.push(
          `${constant} is ${names.light}/${names.dark}, THEME_COLORS["${token}"] is ${pair.light}/${pair.dark}`
        );
      }
      problems.push(...themeTokenProblems(row).map((problem) => `${constant}: ${problem}`));
    }
    for (const [name, value] of Object.entries(classes)) {
      if (swatchNames(value) !== undefined && !Object.hasOwn(COLOR_PAIR_TOKENS, name)) {
        problems.push(`${name}: an exported colour pair no class-role token is pinned for`);
      }
    }
    expect(Object.keys(COLOR_PAIR_TOKENS)).toHaveLength(81);
    expect(problems).toEqual([]);
  });

  test("every colour export of classes.ts and shell-classes.ts resolves every colour utility and matches styles.css light and dark declarations", () => {
    const tables: ColourTables = {
      page: PAGE_COLOR_NAMES,
      theme: THEME_COLOR_NAMES,
      tints: THEME_TINT_NAMES,
    };
    const problems = unpinnedFunctionExports();
    const read = new Set<string>();
    const tokens = new Set<string>();
    for (const [path, classString] of exportClassStrings()) {
      read.add(path);
      const reading = colourEntries(classString, tables);
      for (const token of reading.tokens) tokens.add(token);
      if (reading.unresolved.length > 0) {
        problems.push(
          `${path}: ${reading.unresolved.join(", ")} name no THEME_COLORS, PAGE_COLORS or THEME_TINTS token`
        );
      }
      const base = BASE_COLOUR_ENTRIES[path];
      if (base !== undefined && reading.entries.join(" ") !== [...base].sort().join(" ")) {
        problems.push(
          `${path}: draws ${reading.entries.join(" ") || "no colour"}, the baseline is ${base.join(" ")}`
        );
      }
    }
    for (const path of Object.keys(BASE_COLOUR_ENTRIES)) {
      if (!read.has(path))
        problems.push(`${path}: no longer exported, the baseline has colours there`);
    }
    for (const token of tokens) {
      const theme = THEME_TOKENS.find(([name]) => name === token);
      const tint = TINT_TOKENS.find(([name]) => name === token);
      if (theme !== undefined) problems.push(...themeTokenProblems(theme));
      else if (tint !== undefined)
        problems.push(...tokenProblems(token, "@theme", tint[1], tint[2]));
      else problems.push(`${token}: a token a class reads that no class-role or tint row holds`);
    }
    expect(problems).toEqual([]);
  });
});
