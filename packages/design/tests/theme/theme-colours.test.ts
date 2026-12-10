import { describe, expect, test } from "bun:test";
import {
  type ThemeTokenDeclaration,
  themeTokenDeclarations,
} from "@legion/design/checks/built-css-tokens";
import { SHELL_CLASS_FUNCTION_BRANCHES } from "@legion/design/checks/class-branches";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import {
  type ColourTables,
  colourEntries,
  exportClassStrings,
  exportedNames,
  type LightBlock,
  type SwatchNames,
  swatchNames,
  tokenProblemsIn,
} from "@legion/design/testing/theme-colour-readers";
import * as classes from "@legion/design/theme/classes";
import * as shellClasses from "@legion/design/theme/shell-classes";

/**
 * The shared theme's tokens, checked against the package stylesheet and `THEME_COLORS` in both
 * schemes. The two class modules keep every baseline export and rendered colour. Dispatch's
 * feature and page tables stay in its own theme tests and use the same generic readers.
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
  ["split-action-refused-ink", "slate-400", "slate-500"],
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
  ["split-button-rule", "rgb(255 255 255 / 0.35)"],
  ["contents-shadow", "rgb(0 0 0 / 0.2)"],
  ["sheet-shadow", "rgb(15 23 42 / 0.08)"],
];

// ------------------------------------------------------------------------------------------
// The baseline exports of the two modules of classes.
// ------------------------------------------------------------------------------------------

/** The baseline export names of the shared `shell-classes.ts`. */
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

/** The baseline export names of the shared `classes.ts`, including its interfaces. */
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
  "splitButtonLiveFrame",
  "splitButtonRefusedFrame",
  "splitButtonRule",
  "splitButtonRuleRefused",
  "splitButtonRefusedAction",
  "splitButtonRefusedLive",
  "menuItemActiveBg",
  "menuItemRefusedText",
  "menuRule",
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

/** Each `--color-*` declaration of a top-level `@theme` or `@theme static` block, and of the
 *  `:root` of a top-level dark-scheme block, in the order written, its value collapsed. */
const TOKEN_DECLARATIONS: readonly ThemeTokenDeclaration[] = themeTokenDeclarations(stylesCss).map(
  (declaration) => ({ ...declaration, value: collapsed(declaration.value) })
);

const tokenProblems = tokenProblemsIn(TOKEN_DECLARATIONS);

/** The block `styles.css` declares the class-role token `token`'s light value in. */
function themeBlockOf(token: string): LightBlock {
  return STATIC_THEME_TOKENS.has(token) ? "@theme static" : "@theme";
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

/** Each module of classes, and the branches its function exports are read with. */
const MODULES = [
  ["shell-classes.ts", shellClasses, SHELL_CLASS_FUNCTION_BRANCHES],
  ["classes.ts", classes, undefined],
] as const;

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

describe("the colour tokens of the web app's classes", () => {
  test("preserves every baseline export name of classes.ts and shell-classes.ts (values, functions, types, interfaces, and re-exports)", () => {
    const problems: string[] = [];
    for (const [file, base] of [
      ["shell-classes.ts", BASE_SHELL_CLASSES_EXPORTS],
      ["classes.ts", BASE_CLASSES_EXPORTS],
    ] as const) {
      const names = exportedNames(file, THEME_DIR);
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
    // 60 class-role tokens switch with the scheme; the other 17 are fixed in both.
    expect(THEME_TOKENS.filter(([, , dark]) => dark !== undefined)).toHaveLength(60);
    expect(THEME_TOKENS).toHaveLength(77);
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
    for (const [path, classString] of exportClassStrings(MODULES)) {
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
