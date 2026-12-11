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
  type SwatchNames,
  swatchNames,
  swatchTokenProblemsIn,
  tokenProblemsIn,
} from "@legion/design/testing/theme-colour-readers";
import * as classes from "@legion/design/theme/classes";
import * as palette from "@legion/design/theme/palette";
import * as shellClasses from "@legion/design/theme/shell-classes";
import { SHEET_COLORS } from "@legion/design/theme/tokens";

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

/** Each legacy token's sheet role. The sixteen role values are pinned by sheet-values.test.ts. */
const LEGACY_ROLES = {
  canvas: "bg",
  "surface-recessed": "bg",
  "surface-muted": "surface-hover",
  "surface-muted-strong": "surface-hover",
  "ink-primary": "text",
  "ink-secondary": "text-muted",
  "ink-muted": "text-muted",
  "ink-muted-strong": "text-muted",
  "ink-disabled": "text-muted",
  "split-action-refused-ink": "text-muted",
  "status-pill-ink": "text",
  line: "border",
  "line-strong": "border-strong",
  "dot-unknown": "text-muted",
  focus: "accent",
  "accent-soft": "accent",
  link: "accent",
  "link-hover": "accent",
  "filter-active-ink": "accent",
  "resize-hover": "accent",
  "callout-info": "surface-hover",
  "callout-info-line": "accent",
  "callout-info-title": "text",
  "badge-info": "surface-hover",
  "badge-info-ink": "accent",
  "badge-info-raised": "surface-hover",
  "danger-hover": "danger",
  "danger-hover-line": "danger",
  "callout-danger": "surface",
  "callout-danger-line": "danger",
  "callout-danger-title": "danger",
  "badge-danger": "surface-hover",
  "badge-danger-ink": "danger",
  "badge-danger-raised": "surface-hover",
  "dot-danger": "danger",
  "code-error": "surface",
  "code-error-ink": "text",
  "warning-ink": "progress",
  "warning-line": "progress",
  "callout-warning": "attention-tint",
  "callout-warning-line": "attention",
  "callout-warning-title": "attention",
  "badge-warning": "attention-tint",
  "badge-warning-raised": "attention-tint",
  "dot-warning": "progress",
  "success-hover": "success",
  "callout-success": "surface",
  "callout-success-line": "success",
  "callout-success-body": "success",
  "status-connected": "surface-hover",
  "dot-success": "success",
  "on-accent": "on-primary",
  "primary-hover": "primary",
  checkbox: "primary",
  "quote-accent": "accent",
  "quote-accent-success": "success",
} as const satisfies Readonly<Record<string, keyof typeof SHEET_COLORS>>;

const FIXED_ROLES = {
  backdrop: "sheet-bg-dark",
  rail: "sheet-bg-dark",
  "rail-raised": "sheet-surface-hover-dark",
  "rail-ink": "sheet-text-dark",
  "rail-ink-secondary": "sheet-text-muted-dark",
  "rail-ink-muted": "sheet-text-muted-dark",
  "rail-accent": "sheet-accent-dark",
  "rail-accent-hover": "sheet-accent-dark",
  "rail-danger": "sheet-danger-dark",
  "rail-badge": "sheet-accent-dark",
  "rail-needs-you": "sheet-attention-dark",
  "split-button-rule": "sheet-text-dark",
} as const;

const THEME_TOKENS: readonly TokenRow[] = [
  ...Object.entries(SHEET_COLORS).map(
    ([token, { pair }]): TokenRow => [token, pair.light.name, pair.dark.name]
  ),
  ...Object.entries(LEGACY_ROLES).map(
    ([token, role]): TokenRow => [
      token,
      SHEET_COLORS[role].pair.light.name,
      SHEET_COLORS[role].pair.dark.name,
    ]
  ),
  ...Object.entries(FIXED_ROLES).map(([token, swatch]): TokenRow => [token, swatch]),
];

/** Each exported `ColorPair` constant of `classes.ts` and the class-role token it renders: 70 read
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
  DIFF_REMOVED_BG: "badge-danger-raised",
  FOCUS_ACCENT: "focus",
  INLINE_WARNING_TEXT: "warning-ink",
  LINK: "link",
  LINK_HOVER: "link-hover",
  PRIMARY_BUTTON_DISABLED_BG: "surface-hover",
  PROGRESS_FILL: "success",
  PROGRESS_TRACK: "surface-muted-strong",
  QUOTE_BODY_TEXT: "ink-muted-strong",
  SEARCH_HIT_BG: "badge-warning",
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
  "TRUST_WARNING_BORDER",
  "DECISION_UNSURE_TEXT",
  "DECISION_UNSURE_BORDER",
  "SUGGESTION_ADDED_BG",
  "SUGGESTION_ADDED_TEXT",
  "SUGGESTION_REMOVED_BG",
  "SUGGESTION_REMOVED_TEXT",
  "DIFF_REMOVED_BG",
  "SEARCH_HIT_BG",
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

/** Expected colours by sheet role, or explicit light/dark names for colour keywords.
 *  The comparison expands each role through the independent token table above. */
const BASE_COLOUR_ENTRIES: Readonly<Record<string, readonly string[]>> = {
  "shell-classes.ts › backdrop50": ["bg=backdrop@50"],
  "shell-classes.ts › badgeBlocking.bg": ["bg=surface-hover"],
  "shell-classes.ts › badgeBlocking.text": ["text=danger"],
  "shell-classes.ts › borderDefault": ["border=border"],
  "shell-classes.ts › borderStrong": ["border=border-strong"],
  "shell-classes.ts › borderTransparent": ["border=transparent/transparent"],
  "shell-classes.ts › calloutDangerBg": ["bg=surface"],
  "shell-classes.ts › calloutDangerBorder": ["border=danger"],
  "shell-classes.ts › calloutWarningBg": ["bg=attention-tint"],
  "shell-classes.ts › calloutWarningBorder": ["border=attention"],
  "shell-classes.ts › calloutWarningText": ["text=attention"],
  "shell-classes.ts › canvasText": ["bg=bg", "text=text"],
  "shell-classes.ts › card": ["bg=surface", "border=border"],
  "shell-classes.ts › dangerText": ["text=danger"],
  "shell-classes.ts › disclosureButtonText": ["hover:text=text-muted", "text=text-muted"],
  "shell-classes.ts › dismissButtonText": ["hover:text=text", "text=text-muted"],
  "shell-classes.ts › focusVisibleRing": ["focus-visible:ring=accent"],
  "shell-classes.ts › inputClasses(true)": ["bg=bg", "border=border-strong", "focus:border=accent"],
  "shell-classes.ts › inputClasses(false)": [
    "bg=surface",
    "border=border-strong",
    "focus:border=accent",
  ],
  "shell-classes.ts › kbdHint": ["bg=surface-hover", "text=text-muted"],
  "shell-classes.ts › linkHoverText": ["hover:text=accent"],
  "shell-classes.ts › linkText": ["text=accent"],
  "shell-classes.ts › primaryButtonBg": ["bg=primary", "text=on-primary"],
  "shell-classes.ts › primaryButtonEnabledHoverBg": ["not-refused:hover:bg=primary"],
  "shell-classes.ts › primaryButtonHoverBg": ["hover:bg=primary"],
  "shell-classes.ts › railAccentHoverText": ["hover:text=rail-accent-hover"],
  "shell-classes.ts › railAccentText": ["text=rail-accent"],
  "shell-classes.ts › railActiveBg": ["bg=rail-raised"],
  "shell-classes.ts › railBadgeBg": ["bg=rail-badge"],
  "shell-classes.ts › railBadgeText": ["text=rail"],
  "shell-classes.ts › railBg": ["bg=rail"],
  "shell-classes.ts › railBorder": ["border=rail-raised"],
  "shell-classes.ts › railDangerText": ["text=rail-danger"],
  "shell-classes.ts › railFocusOverlayBg": ["focus:bg=rail"],
  "shell-classes.ts › railFocusOverlayText": ["focus:text=rail-ink"],
  "shell-classes.ts › railHoverBg": ["hover:bg=rail-raised"],
  "shell-classes.ts › railHoverText": ["hover:text=rail-ink"],
  "shell-classes.ts › railMutedText": ["text=rail-ink-muted"],
  "shell-classes.ts › railNeedsYouBadgeBg": ["bg=rail-needs-you"],
  "shell-classes.ts › railNeedsYouBadgeText": ["text=rail"],
  "shell-classes.ts › railSecondaryText": ["text=rail-ink-secondary"],
  "shell-classes.ts › railText": ["text=rail-ink"],
  "shell-classes.ts › secondaryButton": [
    "border=border-strong",
    "not-refused:hover:border=accent",
    "refused:text=text-muted",
    "text=text-muted",
  ],
  "shell-classes.ts › secondaryButtonBorder": ["border=border-strong"],
  "shell-classes.ts › secondaryButtonCompact": [
    "border=border-strong",
    "not-refused:hover:border=accent",
    "refused:text=text-muted",
    "text=text-muted",
  ],
  "shell-classes.ts › secondaryButtonDisabledText": ["refused:text=text-muted"],
  "shell-classes.ts › secondaryButtonHoverBorder": ["not-refused:hover:border=accent"],
  "shell-classes.ts › secondaryButtonText": ["text=text-muted"],
  "shell-classes.ts › skeletonBg": ["bg=surface-hover"],
  "shell-classes.ts › statusConnecting.bg": ["bg=attention-tint"],
  "shell-classes.ts › statusConnecting.text": ["text=progress"],
  "shell-classes.ts › surfaceBg": ["bg=surface"],
  "shell-classes.ts › surfaceMutedBg": ["bg=surface-hover"],
  "shell-classes.ts › textMutedHoverToSecondary": ["hover:text=text-muted", "text=text-muted"],
  "shell-classes.ts › textMutedOnSurface": ["text=text-muted"],
  "shell-classes.ts › textMutedOnSurfaceMuted": ["text=text-muted"],
  "shell-classes.ts › textPrimaryOnCanvas": ["text=text"],
  "shell-classes.ts › textSecondaryOnCanvas": ["text=text-muted"],
  "shell-classes.ts › textSecondaryOnSurface": ["text=text-muted"],
  "shell-classes.ts › textTransparent": ["text=transparent/transparent"],
  "classes.ts › activeTabIndicatorBorder": ["border=accent"],
  "classes.ts › activeTabIndicatorText": ["text=accent"],
  "classes.ts › approvalPill.approved": ["border=success", "text=success"],
  "classes.ts › approvalPill.awaiting": ["border=progress", "text=progress"],
  "classes.ts › approvalPill.changes_requested": ["border=danger", "text=danger"],
  "classes.ts › approvalPill.draft": ["border=border-strong", "text=text-muted"],
  "classes.ts › approvalPill.stale": ["border=progress", "text=progress"],
  "classes.ts › askBlockPill.blocking.bg": ["bg=surface-hover"],
  "classes.ts › askBlockPill.blocking.text": ["text=danger"],
  "classes.ts › askBlockPill.high.bg": ["bg=attention-tint"],
  "classes.ts › askBlockPill.high.text": ["text=progress"],
  "classes.ts › askBlockPill.low.bg": ["bg=surface-hover"],
  "classes.ts › askBlockPill.low.text": ["text=text-muted"],
  "classes.ts › askBlockPill.med.bg": ["bg=surface-hover"],
  "classes.ts › askBlockPill.med.text": ["text=accent"],
  "classes.ts › askUrgencyAccent.blocking": ["border-l=danger"],
  "classes.ts › askUrgencyAccent.high": ["border-l=progress"],
  "classes.ts › askUrgencyAccent.low": ["border-l=text-muted"],
  "classes.ts › askUrgencyAccent.med": ["border-l=accent"],
  "classes.ts › askUrgencyBlockingBorder": ["border-l=danger"],
  "classes.ts › askUrgencyHighBorder": ["border-l=progress"],
  "classes.ts › askUrgencyLowBorder": ["border-l=text-muted"],
  "classes.ts › askUrgencyMedBorder": ["border-l=accent"],
  "classes.ts › backdrop40": ["bg=backdrop@40"],
  "classes.ts › badgeHigh.bg": ["bg=attention-tint"],
  "classes.ts › badgeHigh.text": ["text=progress"],
  "classes.ts › badgeLow.bg": ["bg=surface-hover"],
  "classes.ts › badgeLow.text": ["text=text-muted"],
  "classes.ts › badgeMed.bg": ["bg=surface-hover"],
  "classes.ts › badgeMed.text": ["text=accent"],
  "classes.ts › badgePrimary.bg": ["bg=surface-hover"],
  "classes.ts › badgePrimary.text": ["text=accent"],
  "classes.ts › bgTransparent": ["bg=transparent/transparent"],
  "classes.ts › borderStrongHover": ["hover:border=border-strong"],
  "classes.ts › calloutInfoBg": ["bg=surface-hover"],
  "classes.ts › calloutInfoBorder": ["border=accent"],
  "classes.ts › calloutInfoTitleText": ["text=text"],
  "classes.ts › calloutSuccessBg": ["bg=surface"],
  "classes.ts › calloutSuccessBodyText": ["text=success"],
  "classes.ts › calloutSuccessBorder": ["border=success"],
  "classes.ts › calloutSuccessText": ["text=success"],
  "classes.ts › calloutSuccessTimestampText": ["text=success"],
  "classes.ts › cardHoverBorder": ["hover:border=accent"],
  "classes.ts › checkboxAccent": ["text=primary"],
  "classes.ts › connectionDotConnected": ["bg=success"],
  "classes.ts › connectionDotConnecting": ["bg=progress"],
  "classes.ts › connectionDotFailed": ["bg=danger"],
  "classes.ts › connectionDotOffline": ["bg=text-muted"],
  "classes.ts › controlHoverBorder": ["hover:border=accent"],
  "classes.ts › dangerHoverBorder": ["hover:border=danger"],
  "classes.ts › dangerHoverText": ["hover:text=danger"],
  "classes.ts › dragHandleBg": ["bg=border-strong"],
  "classes.ts › enabledCardHoverBorder": ["not-refused:hover:border=accent"],
  "classes.ts › errorCodeBlockBg": ["bg=surface"],
  "classes.ts › errorCodeBlockText": ["text=text"],
  "classes.ts › focusBorder": ["focus:border=accent"],
  "classes.ts › focusRing": ["focus:ring=accent"],
  "classes.ts › forcedColorsPressedOutline": [
    "forced-colors:aria-pressed:outline=CanvasText/CanvasText",
  ],
  "classes.ts › hasFocusVisibleRing": ["has-focus-visible:ring=accent"],
  "classes.ts › highlightRing": ["ring=accent"],
  "classes.ts › hoverToDangerText": ["hover:text=danger"],
  "classes.ts › inlineWarningText": ["text=progress"],
  "classes.ts › primaryButton": [
    "bg=primary",
    "not-refused:hover:bg=primary",
    "refused:bg=surface-hover",
    "refused:text=text-muted",
    "text=on-primary",
  ],
  "classes.ts › primaryButtonDisabled": ["refused:bg=surface-hover", "refused:text=text-muted"],
  "classes.ts › quoteAccentBorder": ["border=accent"],
  "classes.ts › quoteBodyText": ["text=text-muted"],
  "classes.ts › selectedCardBg": ["bg=surface-hover"],
  "classes.ts › selectedCardBorder": ["border=accent"],
  "classes.ts › statusPill.bg": ["bg=surface-hover"],
  "classes.ts › statusPill.text": ["text=text"],
  "classes.ts › statusPillDot": ["bg=text-muted"],
  "classes.ts › successHoverText": ["hover:text=success"],
  "classes.ts › successQuoteAccentBorder": ["border=success"],
  "classes.ts › successText": ["text=success"],
  "classes.ts › surfaceMutedDisabledBg": ["disabled:bg=surface-hover"],
  "classes.ts › surfaceMutedHoverBg": ["hover:bg=surface-hover"],
  "classes.ts › surfaceMutedStrongBg": ["bg=surface-hover"],
  "classes.ts › surfaceRecessedBg": ["bg=bg"],
  "classes.ts › tableFilterActive": ["bg=surface-hover", "text=accent"],
  "classes.ts › tableResizeActive": ["bg=accent"],
  "classes.ts › tableResizeHover": ["hover:bg=accent"],
  "classes.ts › textMutedOnCanvas": ["text=text-muted"],
  "classes.ts › textMutedOnSelectedCard": ["text=text-muted"],
  "classes.ts › textOptionDescription": ["text=text-muted"],
  "classes.ts › textPrimaryOnSuccessCallout": ["text=text"],
  "classes.ts › textPrimaryOnSurface": ["text=text"],
  "classes.ts › textPrimaryOnSurfaceMuted": ["text=text"],
  "classes.ts › textSecondaryHoverToPrimary": ["hover:text=text", "text=text-muted"],
  "classes.ts › textSecondaryOnSurfaceMuted": ["text=text-muted"],
};

/** Each `--color-*` declaration of a top-level `@theme` or `@theme static` block, and of the
 *  `:root` of a top-level dark-scheme block, in the order written, its value collapsed. */
const TOKEN_DECLARATIONS: readonly ThemeTokenDeclaration[] = themeTokenDeclarations(stylesCss).map(
  (declaration) => ({ ...declaration, value: collapsed(declaration.value) })
);

const tokenProblems = tokenProblemsIn(TOKEN_DECLARATIONS);
const swatchTokenProblems = swatchTokenProblemsIn(TOKEN_DECLARATIONS, Object.values(palette));

/** Shared tokens stay in the build even before a migrated class names them. */
function themeTokenProblems([token, light, dark]: TokenRow): string[] {
  return swatchTokenProblems(token, "@theme static", light, dark);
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
    expect(THEME_TOKENS).toHaveLength(84);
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

  test("legacy CSS aliases point directly to their sheet roles", () => {
    for (const [token, role] of Object.entries(LEGACY_ROLES)) {
      expect(tokenProblems(token, "@theme static", `var(--color-${role})`, undefined)).toEqual([]);
    }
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
    expect(Object.keys(COLOR_PAIR_TOKENS)).toHaveLength(76);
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
      const base = BASE_COLOUR_ENTRIES[path]?.map((entry) =>
        entry.replace(/=([\w-]+)(@\d+)?$/, (_match, token: string, alpha: string | undefined) => {
          const row = THEME_TOKENS.find(([name]) => name === token);
          if (row === undefined) throw new Error(`No expected sheet role for ${token}`);
          return `=${row[1]}/${row[2] ?? row[1]}${alpha ?? ""}`;
        })
      );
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
      if (theme !== undefined) problems.push(...themeTokenProblems(theme));
      else problems.push(`${token}: a token a class reads that no class-role row holds`);
    }
    expect(problems).toEqual([]);
  });
});
