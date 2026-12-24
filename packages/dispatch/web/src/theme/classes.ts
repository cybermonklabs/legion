import type { IssueStatus } from "@legion/contracts/dispatch-tools-constants";

import type { Swatch } from "./palette";
import * as P from "./palette";
import {
  badgeBlocking,
  calloutDangerBg,
  focusVisibleRing,
  pageInkText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
} from "./shell-classes";

export type ColorPair = Readonly<Record<"light" | "dark", Swatch>>;

function pair(light: Swatch, dark = light): ColorPair {
  return { dark, light };
}

export interface ContrastCheck {
  readonly description: string;
  readonly foreground: ColorPair;
  readonly background: ColorPair;
  readonly minRatio: 4.5 | 3;
}

export const CONTRAST_CHECKS: ContrastCheck[] = [];

function registerText(
  description: string,
  foreground: ColorPair,
  background: ColorPair,
  minRatio: 4.5 | 3 = 4.5
): void {
  CONTRAST_CHECKS.push({ background, description, foreground, minRatio });
}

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
  "switch-on": pair(P.SKY_600, P.SKY_500),
  "filter-active-ink": pair(P.SKY_700, P.SKY_300),
  "resize-hover": pair(P.SKY_300, P.SKY_700),
  "callout-info": pair(P.SKY_50, P.SKY_950),
  "callout-info-line": pair(P.SKY_200, P.SKY_900),
  "callout-info-title": pair(P.SKY_950, P.SKY_300),
  "badge-info": pair(P.SKY_100, P.SKY_950),
  "badge-info-ink": pair(P.SKY_800, P.SKY_300),
  "badge-info-raised": pair(P.SKY_100, P.SKY_900),
  "badge-info-hover": pair(P.SKY_200, P.SKY_900),
  "badge-info-outline": pair(P.SKY_300, P.SKY_800),
  "badge-info-edge": pair(P.SKY_200, P.SKY_800),
  danger: pair(P.ROSE_700, P.ROSE_400),
  "danger-hover": pair(P.ROSE_900, P.ROSE_300),
  "danger-hover-line": pair(P.ROSE_300, P.ROSE_800),
  "callout-danger": pair(P.ROSE_50, P.ROSE_950),
  "callout-danger-line": pair(P.ROSE_200, P.ROSE_900),
  "callout-danger-title": pair(P.ROSE_950, P.ROSE_300),
  "badge-danger": pair(P.ROSE_100, P.ROSE_950),
  "badge-danger-ink": pair(P.ROSE_800, P.ROSE_300),
  "badge-danger-raised": pair(P.ROSE_100, P.ROSE_900),
  "badge-danger-hover": pair(P.ROSE_200, P.ROSE_900),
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
  "reference-line": pair(P.SKY_300),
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
  "selection-bar": pair(P.NEUTRAL_900),
  "selection-bar-ink": pair(P.NEUTRAL_100),
  "selection-bar-key-ink": pair(P.NEUTRAL_300),
  "status-triage": pair(P.SLATE_200),
  "status-icebox": pair(P.SLATE_300),
  "status-backlog": pair(P.SLATE_400),
  "status-todo": pair(P.SLATE_500),
  "status-in-progress": pair(P.AMBER_200),
  "status-testing": pair(P.AMBER_300),
  "status-needs-review": pair(P.AMBER_400),
  "status-retro": pair(P.AMBER_500),
  "status-done": pair(P.EMERALD_700),
  "status-ink": pair(P.SLATE_900),
} as const satisfies Readonly<Record<string, ColorPair>>;

export const THEME_TINTS = ["details-scrim", "split-button-rule", "selection-bar-tint"] as const;

export const CANVAS = THEME_COLORS.canvas;
export const SURFACE = THEME_COLORS.surface;
export const SURFACE_MUTED = THEME_COLORS["surface-muted"];
export const SURFACE_MUTED_STRONG = THEME_COLORS["surface-muted-strong"];
export const SURFACE_RECESSED = THEME_COLORS["surface-recessed"];

export const surfaceMutedHoverBg = "hover:bg-surface-muted";
export const surfaceMutedStrongBg = "bg-surface-muted-strong";
export const surfaceRecessedBg = "bg-surface-recessed";

export const TEXT_PRIMARY = THEME_COLORS["ink-primary"];
export const TEXT_SECONDARY = THEME_COLORS["ink-secondary"];
export const TEXT_MUTED = THEME_COLORS["ink-muted"];
export const TEXT_DISABLED = THEME_COLORS["ink-disabled"];
export const TEXT_MUTED_ON_SURFACE_MUTED = THEME_COLORS["ink-muted-strong"];

export const textPrimaryOnSurface = "text-ink-primary";
export const textMutedOnCanvas = "text-ink-muted";
export const textPrimaryOnSurfaceMuted = "text-ink-primary";
export const textSecondaryOnSurfaceMuted = "text-ink-secondary";
export const textMutedOnSelectedCard = "text-ink-muted-strong";
export const textSecondaryHoverToPrimary = "text-ink-secondary hover:text-ink-primary";
export const surfaceMutedDisabledBg = "disabled:bg-surface-muted";

registerText("primary text on canvas", TEXT_PRIMARY, CANVAS);
registerText("primary text on surface", TEXT_PRIMARY, SURFACE);
registerText("secondary text on canvas", TEXT_SECONDARY, CANVAS);
registerText("secondary text on surface", TEXT_SECONDARY, SURFACE);
registerText("muted text on canvas", TEXT_MUTED, CANVAS);
registerText("muted text on surface", TEXT_MUTED, SURFACE);
registerText("primary text on surface-muted", TEXT_PRIMARY, SURFACE_MUTED);
registerText("secondary text on surface-muted", TEXT_SECONDARY, SURFACE_MUTED);
registerText("muted text on surface-muted", TEXT_MUTED_ON_SURFACE_MUTED, SURFACE_MUTED);
registerText("muted text (surface-muted shade) on surface", TEXT_MUTED_ON_SURFACE_MUTED, SURFACE);

export const BORDER_DEFAULT = THEME_COLORS.line;
export const BORDER_STRONG = THEME_COLORS["line-strong"];
export const FOCUS_ACCENT = THEME_COLORS.focus;
export const CARD_HOVER_ACCENT = THEME_COLORS["accent-soft"];
export const CONTROL_HOVER_ACCENT = THEME_COLORS.accent;

export const borderStrongHover = "hover:border-line-strong";
export const focusBorder = "focus:border-focus";
export const focusWithinBorder = "focus-within:border-focus";
export const focusRing = "focus:ring-focus";
export const focusWithinRing = "focus-within:ring-focus";
export const groupFocusVisibleRing = "group-focus-visible:ring-2 group-focus-visible:ring-focus";
export const hasFocusVisibleRing = "has-focus-visible:ring-focus";
export const cardHoverBorder = "hover:border-accent-soft";
export const enabledCardHoverBorder = "not-refused:hover:border-accent-soft";
export const controlHoverBorder = "hover:border-accent";
export const forcedColorsPressedOutline =
  // design-allow focus: the pressed chip's system-color outline marks selection, not focus.
  "forced-colors:aria-pressed:outline-2 forced-colors:aria-pressed:outline-offset-2 forced-colors:aria-pressed:outline-[CanvasText]";

registerText("focus ring on canvas", FOCUS_ACCENT, CANVAS, 3);
registerText("focus ring on surface", FOCUS_ACCENT, SURFACE, 3);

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
export const hoverToDangerText = "hover:text-danger";

registerText("link on surface", LINK, SURFACE);
registerText("link hover on surface", LINK_HOVER, SURFACE);
registerText("link on canvas", LINK, CANVAS);
registerText("link hover on canvas", LINK_HOVER, CANVAS);
registerText("danger text on surface", DANGER_TEXT, SURFACE);
registerText("danger text on canvas", DANGER_TEXT, CANVAS);
registerText("success text on surface", SUCCESS_TEXT, SURFACE);
registerText("success text on canvas", SUCCESS_TEXT, CANVAS);

const ISSUE_STATUS_SCALE: Record<IssueStatus, readonly [string, ColorPair, ColorPair]> = {
  triage: [
    "bg-status-triage text-status-ink",
    THEME_COLORS["status-triage"],
    THEME_COLORS["status-ink"],
  ],
  icebox: [
    "bg-status-icebox text-status-ink",
    THEME_COLORS["status-icebox"],
    THEME_COLORS["status-ink"],
  ],
  backlog: [
    "bg-status-backlog text-status-ink",
    THEME_COLORS["status-backlog"],
    THEME_COLORS["status-ink"],
  ],
  todo: ["bg-status-todo text-on-accent", THEME_COLORS["status-todo"], THEME_COLORS["on-accent"]],
  in_progress: [
    "bg-status-in-progress text-status-ink",
    THEME_COLORS["status-in-progress"],
    THEME_COLORS["status-ink"],
  ],
  testing: [
    "bg-status-testing text-status-ink",
    THEME_COLORS["status-testing"],
    THEME_COLORS["status-ink"],
  ],
  needs_review: [
    "bg-status-needs-review text-status-ink",
    THEME_COLORS["status-needs-review"],
    THEME_COLORS["status-ink"],
  ],
  retro: [
    "bg-status-retro text-status-ink",
    THEME_COLORS["status-retro"],
    THEME_COLORS["status-ink"],
  ],
  done: ["bg-status-done text-on-accent", THEME_COLORS["status-done"], THEME_COLORS["on-accent"]],
};
export const issueStatusScale: Record<IssueStatus, string> = {
  triage: ISSUE_STATUS_SCALE.triage[0],
  icebox: ISSUE_STATUS_SCALE.icebox[0],
  backlog: ISSUE_STATUS_SCALE.backlog[0],
  todo: ISSUE_STATUS_SCALE.todo[0],
  in_progress: ISSUE_STATUS_SCALE.in_progress[0],
  testing: ISSUE_STATUS_SCALE.testing[0],
  needs_review: ISSUE_STATUS_SCALE.needs_review[0],
  retro: ISSUE_STATUS_SCALE.retro[0],
  done: ISSUE_STATUS_SCALE.done[0],
};
for (const [status, [, background, foreground]] of Object.entries(ISSUE_STATUS_SCALE))
  registerText(`issue status scale: ${status}`, foreground, background);
export const tableFilterActive = "bg-badge-info-raised text-filter-active-ink";
registerText(
  "active table filter",
  THEME_COLORS["filter-active-ink"],
  THEME_COLORS["badge-info-raised"]
);
export const tableResizeActive = "bg-accent";
export const tableResizeHover = "hover:bg-resize-hover";
registerText("link on surface-muted", LINK, SURFACE_MUTED);
registerText("link on surface-recessed", LINK, SURFACE_RECESSED);
registerText("secondary text on surface-recessed", TEXT_SECONDARY, SURFACE_RECESSED);
registerText("muted text on surface-recessed", TEXT_MUTED, SURFACE_RECESSED);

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
export const INLINE_WARNING_TEXT = THEME_COLORS["warning-ink"];

export const calloutSuccessBorder = "border-callout-success-line";
export const calloutSuccessBg = "bg-callout-success";
export const calloutSuccessText = "text-success-hover";
export const CALLOUT_SUCCESS_BODY_TEXT = THEME_COLORS["callout-success-body"];
export const CALLOUT_SUCCESS_TIMESTAMP_TEXT = THEME_COLORS.success;
export const calloutSuccessBodyText = "text-callout-success-body";
export const calloutSuccessTimestampText = "text-success";
export const quoteAccentBorder = "border-quote-accent";
export const successQuoteAccentBorder = "border-quote-accent-success";
export const QUOTE_BODY_TEXT = THEME_COLORS["ink-muted-strong"];
export const quoteBodyText = "text-ink-muted-strong";
export const askQuestionProse =
  // design-allow type: preserve the question's distinct 24 px supporting-paragraph pitch.
  "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-ink-secondary";
export const SELECTED_CARD_BORDER = THEME_COLORS.accent;
export const SELECTED_CARD_BG = THEME_COLORS["callout-info"];
export const TEXT_OPTION_DESCRIPTION = THEME_COLORS["ink-muted-strong"];
export const selectedCardBorder = "border-accent";
export const selectedCardBg = "bg-callout-info";
export const textOptionDescription = "text-ink-muted-strong";
export const checkboxAccent = "text-checkbox";
export const dragHandleBg = "bg-line-strong";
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
registerText("success text on surface-muted", SUCCESS_TEXT, SURFACE_MUTED);
registerText("danger text on surface-muted", DANGER_TEXT, SURFACE_MUTED);
registerText("inline warning text on surface-muted", INLINE_WARNING_TEXT, SURFACE_MUTED);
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
registerText(
  "option description text on surface-recessed",
  TEXT_OPTION_DESCRIPTION,
  SURFACE_RECESSED
);

export const PROGRESS_TRACK = SURFACE_MUTED_STRONG;
export const PROGRESS_FILL = SUCCESS_TEXT;
export const PROGRESS_FILL_DONE = THEME_COLORS["success-strong"];
export const TRUST_WARNING_BORDER = THEME_COLORS["warning-line"];

export const progressTrack = "bg-surface-muted-strong";
export const progressFill = "bg-success";
export const progressFillDone = "bg-success-strong";
export const trustWarningBorder = "border-warning-line";

registerText("progress fill on its track", PROGRESS_FILL, PROGRESS_TRACK, 3);
registerText("finished progress bar on surface", PROGRESS_FILL_DONE, SURFACE, 3);
registerText("trust warning outline on surface", TRUST_WARNING_BORDER, SURFACE, 3);
registerText("trust warning outline on canvas", TRUST_WARNING_BORDER, CANVAS, 3);

export const DECISION_UNSURE_TEXT = THEME_COLORS["warning-ink"];
export const DECISION_UNSURE_BORDER = THEME_COLORS["warning-line"];
export const decisionUnsureText = "text-warning-ink";
export const decisionUnsureBorder = "border-l-warning-line";
export const decisionUnsureAccent = `${decisionUnsureBorder} ${decisionUnsureText}`;

registerText("decision unsure text on surface", DECISION_UNSURE_TEXT, SURFACE);
registerText("decision unsure rule on surface", DECISION_UNSURE_BORDER, SURFACE, 3);

export const SUGGESTION_ADDED_BG = THEME_COLORS["callout-success"];
export const SUGGESTION_ADDED_TEXT = THEME_COLORS["callout-success-body"];
export const SUGGESTION_REMOVED_BG = THEME_COLORS["callout-danger"];
export const SUGGESTION_REMOVED_TEXT = THEME_COLORS["badge-danger-ink"];
export const DIFF_ADDED_BG = THEME_COLORS["diff-added"];
export const DIFF_ADDED_TEXT = THEME_COLORS["diff-added-ink"];
export const DIFF_REMOVED_BG = THEME_COLORS["badge-danger-raised"];
export const DIFF_REMOVED_TEXT = THEME_COLORS["diff-removed-ink"];

export const suggestionAddedBg = "bg-callout-success";
export const suggestionAddedText = "text-callout-success-body";
export const suggestionRemovedBg = "bg-callout-danger";
export const suggestionRemovedText = "text-badge-danger-ink";
export const diffAddedBg = "bg-diff-added";
export const diffAddedText = "text-diff-added-ink";
export const diffRemovedBg = "bg-badge-danger-raised";
export const diffRemovedText = "text-diff-removed-ink";

registerText("suggestion-added text", SUGGESTION_ADDED_TEXT, SUGGESTION_ADDED_BG);
registerText("suggestion-removed text", SUGGESTION_REMOVED_TEXT, SUGGESTION_REMOVED_BG);
registerText("diff-added text", DIFF_ADDED_TEXT, DIFF_ADDED_BG);
registerText("diff-removed text", DIFF_REMOVED_TEXT, DIFF_REMOVED_BG);

export const SEARCH_HIT_BG = THEME_COLORS["badge-warning"];
export const SEARCH_HIT_TEXT = THEME_COLORS["search-hit-ink"];
export const searchHitBg = "bg-badge-warning";
export const searchHitText = "text-search-hit-ink";

registerText("search hit text", SEARCH_HIT_TEXT, SEARCH_HIT_BG);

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
export const badgePrimaryHoverBg = "hover:bg-badge-info-hover";
export const badgeBlockingHoverBg = "hover:bg-badge-danger-hover";
registerText(
  "primary badge text on its hover",
  BADGE_PRIMARY_TEXT,
  THEME_COLORS["badge-info-hover"]
);
registerText(
  "blocking badge text on its hover",
  BADGE_BLOCKING_TEXT,
  THEME_COLORS["badge-danger-hover"]
);

export const priorityBadge = [badgeLow, badgeLow, badgeLow, badgeLow] as const;

export const askUrgencyBlockingBorder = "border-l-dot-danger";
export const askUrgencyHighBorder = "border-l-ink-disabled";
export const askUrgencyMedBorder = "border-l-ink-disabled";
export const askUrgencyLowBorder = "border-l-ink-disabled";
export const askUrgencyAccent = {
  blocking: askUrgencyBlockingBorder,
  high: askUrgencyHighBorder,
  low: askUrgencyLowBorder,
  med: askUrgencyMedBorder,
} as const;
export const askBlockTint = {
  blocking: calloutDangerBg,
  high: surfaceRecessedBg,
  low: surfaceRecessedBg,
  med: surfaceRecessedBg,
} as const;
export const ASK_BLOCK_PILL_BLOCKING_BG = THEME_COLORS["badge-danger-raised"];
export const askBlockPill = {
  blocking: { bg: "bg-badge-danger-raised", text: badgeBlocking.text },
  high: badgeLow,
  low: badgeLow,
  med: badgeLow,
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
  "muted text (surface-muted shade) on surface-recessed",
  TEXT_MUTED_ON_SURFACE_MUTED,
  SURFACE_RECESSED
);
registerText("decision pill: blocking", BADGE_BLOCKING_TEXT, ASK_BLOCK_PILL_BLOCKING_BG);
registerText("danger text on danger callout", DANGER_TEXT, CALLOUT_DANGER_BG);
registerText("danger text on warning callout", DANGER_TEXT, CALLOUT_WARNING_BG);
registerText("danger text on surface-recessed", DANGER_TEXT, SURFACE_RECESSED);
export const STATUS_PILL_BG = THEME_COLORS["surface-muted"];
export const STATUS_PILL_TEXT = THEME_COLORS["status-pill-ink"];
export const statusPill = {
  bg: "bg-surface-muted",
  text: "text-status-pill-ink",
};

registerText("issue-status pill", STATUS_PILL_TEXT, STATUS_PILL_BG);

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

export const connectionDotConnected = "bg-dot-success";
export const connectionDotConnecting = "bg-dot-warning";
export const connectionDotOffline = "bg-dot-unknown";
export const connectionDotFailed = "bg-dot-danger";

export const unreadDotBg = "bg-accent";

export const PRIMARY_BUTTON_DISABLED_BG = THEME_COLORS["line-strong"];
export const primaryButtonDisabled =
  "refused:cursor-not-allowed refused:bg-line-strong refused:text-ink-secondary";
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

export const splitButtonLiveFrame = "border-primary";
export const splitButtonRefusedFrame = "border-line-strong bg-surface";
export const splitButtonRule = "bg-split-button-rule";
export const splitButtonRuleRefused = "bg-line-strong";
export const splitButtonRefusedAction =
  "refused:cursor-not-allowed refused:text-split-action-refused-ink";
export const splitButtonRefusedLive = "text-ink-secondary hover:bg-surface-muted";
registerText("split button chevron while the action is refused", TEXT_SECONDARY, SURFACE);
registerText(
  "split button chevron on its hover while the action is refused",
  TEXT_SECONDARY,
  SURFACE_MUTED
);
export const badgePrimaryOutline =
  "border border-badge-info-outline text-badge-info-ink hover:bg-callout-info";
registerText("primary outline badge text on surface", BADGE_PRIMARY_TEXT, SURFACE);
export const badgePrimaryEdge = "border-badge-info-edge";

export const menuItemActiveBg = "not-refused:hover:bg-surface-muted focus-visible:bg-surface-muted";
export const menuItemRefusedText = "refused:cursor-default refused:text-ink-disabled";
export const menuRule = "bg-line";

export const selectionBarBg = "border-selection-bar-tint bg-selection-bar";
export const selectionBarShadow = "shadow-[0_6px_18px_var(--color-contents-shadow)]";
export const selectionBarText = "text-selection-bar-ink";
export const selectionBarKey = "bg-selection-bar-tint text-selection-bar-key-ink";
export const selectionBarButtonHoverBg = "hover:bg-selection-bar-tint";
registerText(
  "selection bar action",
  THEME_COLORS["selection-bar-ink"],
  THEME_COLORS["selection-bar"]
);
registerText(
  "selection bar key",
  THEME_COLORS["selection-bar-key-ink"],
  THEME_COLORS["selection-bar"]
);

export const growingField =
  "field-sizing-content max-h-[50vh] touch-floor:min-h-[calc(2lh+1rem+2px)]!";

registerText("rail primary text", THEME_COLORS["rail-ink"], THEME_COLORS.rail);
registerText("rail secondary text", THEME_COLORS["rail-ink-secondary"], THEME_COLORS.rail);
registerText("rail muted text", THEME_COLORS["rail-ink-muted"], THEME_COLORS.rail);
registerText("rail link text", THEME_COLORS["rail-accent"], THEME_COLORS.rail);
registerText("rail error text", THEME_COLORS["rail-danger"], THEME_COLORS.rail);
registerText("rail unread-count badge text", THEME_COLORS.rail, THEME_COLORS["rail-badge"]);
registerText("rail needs-you badge text", THEME_COLORS.rail, THEME_COLORS["rail-needs-you"]);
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

export const PAGE_COLORS = {
  "icon-rail": pair(P.ICON_RAIL),
  "icon-rail-accent": pair(P.ICON_RAIL_ACCENT),
  "icon-rail-active": pair(P.ICON_RAIL_ACTIVE),
  "icon-rail-text": pair(P.ICON_RAIL_TEXT),
  "page-bullet": pair(P.PAGE_BULLET, P.SLATE_500),
  "page-agent": pair(P.PAGE_AGENT, P.SLATE_400),
  "page-check": pair(P.PAGE_CHECK, P.INDIGO_400),
  "page-check-tint": pair(P.PAGE_CHECK_TINT, P.INDIGO_950),
  "page-child": pair(P.PAGE_CHILD, P.PINK_400),
  "page-child-text": pair(P.PINK_700, P.PINK_400),
  "page-child-tint": pair(P.PAGE_CHILD_TINT, P.PINK_950),
  "page-decision": pair(P.PAGE_DECISION, P.VIOLET_400),
  "page-decision-tint": pair(P.PAGE_DECISION_TINT, P.VIOLET_950),
  "page-failed": pair(P.PAGE_FAILED, P.RED_400),
  "page-guide": pair(P.PAGE_GUIDE, P.SLATE_800),
  "page-hair": pair(P.PAGE_HAIR, P.SLATE_700),
  "page-in-progress": pair(P.PAGE_IN_PROGRESS, P.AMBER_400),
  "page-ink": pair(P.PAGE_INK, P.SLATE_100),
  "page-issue": pair(P.PAGE_ISSUE, P.STONE_300),
  "page-lens": pair(P.PAGE_LENS, P.FUCHSIA_400),
  "page-lens-tint": pair(P.PAGE_LENS_TINT, P.FUCHSIA_950),
  "page-line": pair(P.PAGE_LINE, P.SLATE_800),
  "page-mark": pair(P.PAGE_MARK, P.SLATE_800),
  "page-muted": pair(P.PAGE_MUTED, P.SLATE_300),
  "page-not-run": pair(P.PAGE_NOT_RUN, P.GRAY_400),
  "page-pane": pair(P.PAGE_PANE, P.SLATE_900),
  "page-paper": pair(P.PAGE_PAPER, P.SLATE_950),
  "page-passed": pair(P.PAGE_PASSED, P.GREEN_400),
  "page-person": pair(P.PAGE_INK, P.SLATE_100),
  "page-person-tint": pair(P.PAGE_PERSON_TINT, P.STONE_800),
  "page-question": pair(P.PAGE_QUESTION, P.BLUE_400),
  "page-question-tint": pair(P.PAGE_QUESTION_TINT, P.BLUE_950),
  "page-quiet": pair(P.PAGE_QUIET, P.SLATE_400),
  "page-statement": pair(P.PAGE_STATEMENT, P.TEAL_400),
  "page-statement-tint": pair(P.PAGE_STATEMENT_TINT, P.TEAL_950),
  "page-step": pair(P.PAGE_STEP, P.AMBER_400),
  "page-step-tint": pair(P.PAGE_STEP_TINT, P.AMBER_950),
  "page-waiting": pair(P.PAGE_WAITING, P.ORANGE_400),
  "page-waiting-text": pair(P.PAGE_WAITING_TEXT, P.ORANGE_300),
  "page-waiting-tint": pair(P.PAGE_WAITING_TINT, P.ORANGE_950),
  "page-words": pair(P.PAGE_WORDS, P.SLATE_200),
} as const satisfies Readonly<Record<string, ColorPair>>;

function pageColor(name: keyof typeof PAGE_COLORS): ColorPair {
  return PAGE_COLORS[name];
}

export const pagePaperBg = "bg-page-paper";
export const pageHairBorder = "border-page-hair";
export const pagePaneBg = "bg-page-pane";
export const pageMarkBg = "bg-page-mark";
export const pageGuideBg = "bg-page-guide";
export const pageInkBg = "bg-page-ink";
export const pageInkBorder = "border-page-ink";
export const pageHairBg = "bg-page-hair";
export const pageQuestionBg = "bg-page-question";
export const pagePersonBg = "bg-page-person";
export const pageIssueBg = "bg-page-issue";
export const pageWaitingBg = "bg-page-waiting";

export const pageHeaderControl = `inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center ${
  // design-allow spacing: this gap lets the compact header control fit its 24 px target.
  "gap-1.5"
} ${
  // design-allow radius: preserve the issue header's approved control shape.
  "rounded-[7px]"
} border ${
  // design-allow spacing: retain the horizontal inset of the compact header control.
  "px-2.5"
} text-xs ${
  // design-allow type: 20 px of text plus padding and borders gives a 24 px desktop target.
  "leading-5"
} font-medium md:min-h-0 md:min-w-0 md:py-px border-page-line bg-page-paper text-page-muted ${focusVisibleRing}`;
export const pageField =
  "border-page-hair bg-page-paper text-page-ink placeholder:text-page-quiet focus:border-page-ink";
export const pageStatusProgressText = "text-page-in-progress";
export const pageStatusDoneText = "text-page-passed";
export const pageStatusIdleText = "text-page-not-run";
export const pageWaitingChip = "border-page-waiting bg-page-waiting-tint text-page-waiting-text";
export const pageLabelChip = "border-page-hair bg-page-pane text-page-muted";
export const pageAvatar = "bg-page-ink text-page-paper";
export const pageSegmentProgressBg = "bg-page-in-progress";
export const pageSegmentBg = "bg-page-hair";
export const pageRowBorder = "border-page-line";
export const pageRowHoverBg = "hover:bg-page-mark";
export const pageFailedText = "text-page-failed";
export const pageDecisionText = "text-page-decision";

export const dsCardFrame = "border-page-line bg-page-pane";
export const dsCardHead = `${pageMarkBg}`;
export const dsGhostHoverOnHead = "not-refused:hover:bg-page-hair";
export const dsGhostRefused = "refused:cursor-not-allowed refused:text-ink-disabled";
export const dsStrokePaper = "stroke-page-paper";
export const dsRedText = `${pageFailedText}`;
export const dsOrangeText = "text-page-waiting-text";
export const dsLinkText = "text-page-question";

export const pageWordsText = "text-page-words";
export const pageGuideLineBg = "bg-page-line";
export const pageFocusedRow =
  "bg-page-pane shadow-[0_0_0_1px_var(--color-page-hair),inset_3px_0_0_var(--color-page-muted)]";
// design-allow spacing: align the reader's own words after their two-pixel leading rule.
export const pageOwnWordsRule = "shadow-[inset_2px_0_0_var(--color-page-ink)] pl-2.5";
export const pageFoldedHalo = "shadow-[0_0_0_4px_var(--color-page-hair)]";
// design-allow focus: mark the conversation point even when the keyboard is elsewhere.
export const pagePointRing = "outline-[1.5px] outline-offset-2 outline-page-quiet";
// design-allow focus: preserve the point marker outside a folded branch's halo.
export const pagePointRingFolded = "outline-[1.5px] outline-offset-[5px] outline-page-quiet";
// design-allow focus: the ring traces the conversation path, not keyboard focus.
export const pagePathRing = "outline-1 outline-offset-2 outline-page-bullet";
// design-allow focus: keep the path marker outside a folded branch's halo.
export const pagePathRingFolded = "outline-1 outline-offset-[5px] outline-page-bullet";
export const pageKindBullet = {
  agent: "bg-page-bullet",
  check: "bg-page-check",
  child: "bg-page-child",
  context: "bg-page-hair",
  decision: "bg-page-decision",
  issue: "bg-page-issue",
  person: "bg-page-person",
  question: "bg-page-question",
  statement: "bg-page-statement",
  step: "bg-page-step",
} as const;
export const pageKindTag = {
  agent: "text-page-quiet",
  check: "text-page-check",
  child: "text-page-child-text",
  context: "text-page-quiet",
  decision: "text-page-decision",
  issue: "text-page-issue",
  person: "text-page-ink",
  question: "text-page-question",
  statement: "text-page-statement",
  step: "text-page-step",
} as const;
export const pageStateText = {
  decision: "text-page-decision",
  failed: "text-page-failed",
  notRun: "text-page-not-run",
  passed: "text-page-passed",
  quiet: "text-page-quiet",
  waiting: "text-page-waiting-text",
} as const;

export const pageComposer = {
  answering:
    "border-page-waiting shadow-[0_0_0_1px_var(--color-page-waiting),0_2px_12px_var(--color-composer-shadow)] focus-within:border-page-waiting",
  box:
    "group flex min-w-0 flex-col " +
    // design-allow spacing: keep the approved spacing between the composer field and its controls.
    "gap-[3px] " +
    // design-allow radius: preserve the issue composer's approved outer shape.
    "rounded-[10px] border border-page-hair bg-page-paper " +
    // design-allow spacing: keep the composer within its compact resting height.
    "py-[5px] " +
    // design-allow spacing: retain the end inset beside the composer's Send control.
    "pr-1.5 pl-3 shadow-[0_2px_12px_var(--color-composer-shadow)] focus-within:border-page-ink",
  chip:
    // design-allow type: retain the composer chip's height beside its native field.
    "inline-flex items-center gap-1 rounded-full border px-2 text-xs leading-5 font-semibold max-[761px]:hidden max-[761px]:group-focus-within:inline-flex",
  chipOff: {
    ask: "border-page-question bg-page-paper text-page-question",
    comment: "border-page-ink bg-page-paper text-page-ink",
  },
  chipOn: {
    ask: "border-page-question bg-page-question text-page-paper",
    comment: "border-page-ink bg-page-ink text-page-paper",
  },
  // design-allow spacing: preserve the compact wrap threshold of the composer's controls.
  controls: "flex flex-none flex-wrap items-center gap-[5px] pb-px",
  field:
    "block " +
    // design-allow size: cap autosizing so the composer cannot replace the outline viewport.
    "max-h-[150px] " +
    // design-allow size: the empty field is one approved 24 px line with one pixel above and below.
    "min-h-[26px] min-w-0 flex-1 resize-none border-0 bg-transparent py-px " +
    // design-allow type: the prose editor matches the outline's approved 15 px body.
    "text-[15px] " +
    // design-allow type: preserve the composer autosizer's 24 px line pitch.
    "leading-6 text-page-ink outline-none placeholder:truncate placeholder:text-page-quiet max-[761px]:group-focus-within:basis-full",
  // design-allow spacing: keep the phone composer's fade below its fixed outline inset.
  foot: "bg-[linear-gradient(transparent,var(--color-page-paper)_8px)] pt-2 pb-2 max-[761px]:pt-2.5",
  line: "flex min-w-0 items-end gap-2 max-[761px]:group-focus-within:flex-wrap",
  option:
    // design-allow type: keep the target option aligned with the composer chip beside it.
    "inline-flex items-center gap-1 rounded-full border border-page-waiting px-2 text-xs leading-5 font-semibold text-page-waiting-text aria-pressed:bg-page-waiting-tint aria-pressed:text-page-ink",
  target:
    // design-allow spacing: keep the target chip's text and clear action together on a narrow phone.
    "flex min-w-0 max-w-full items-center gap-1.5 self-start rounded-md bg-page-pane pl-2 text-xs leading-prose text-page-muted",
  targetAnswering: "bg-page-waiting-tint text-page-waiting-text",
  targetClear: `flex-none ${
    // design-allow spacing: the clear button uses the composer chip's compact inset.
    "px-1.5"
  } text-sm ${
    // design-allow type: retain the target clear button's line height beside the 22 px label.
    "leading-5"
  } text-page-quiet`,
} as const;
// design-allow radius: match the approved Send control in the issue composer.
const pageSendBox = `ml-1 rounded-[7px] px-3 py-px text-xs leading-prose font-semibold text-page-paper refused:cursor-default refused:bg-page-hair refused:text-page-muted ${focusVisibleRing}`;
export const pageSend = `${pageSendBox} bg-page-ink`;
export const pageSendAnswer = `${pageSendBox} bg-page-waiting-text`;

export const pageComposerControl = "inline-flex items-center justify-center";

export const pageRowActs =
  // design-allow type: 24 px rows keep the wrapped inline actions separately tappable.
  "flex min-w-0 flex-wrap items-center gap-x-4 text-xs leading-6 font-medium text-page-muted";
export const pageRowAct = "hover:text-page-ink hover:underline";
export const pageRowOption = `${
  // design-allow spacing: paint the option bleed without shifting its text from the node column.
  "-ml-1.5"
} flex w-[calc(100%+6px)] items-baseline gap-2 ${
  // design-allow radius: preserve the prototype's option shape inside the outline.
  "rounded-[5px]"
} ${
  // design-allow spacing: return the option label to the node's text after the background bleed.
  "px-1.5"
} text-left hover:bg-page-waiting-tint aria-pressed:bg-page-waiting-tint aria-pressed:font-semibold aria-pressed:text-page-ink`;

export const pageMenu = `absolute top-full ${
  // design-allow layer: this absolute menu only clears its own issue-page controls.
  "z-30"
} mt-1 flex ${
  // design-allow size: retain the approved Add menu minimum so the option labels do not reflow.
  "min-w-[260px]"
} flex-col ${
  // design-allow radius: retain the approved Add menu shape.
  "rounded-[10px]"
} border ${
  // design-allow spacing: keep option paint inside the compact Add menu's frame.
  "p-1.5"
} shadow-[0_12px_30px_var(--color-menu-shadow)] ${pageHairBorder} ${pagePaperBg}`;
export const pageMenuItem = `min-h-11 ${
  // design-allow radius: the approved Add menu item follows the menu's inner contour.
  "rounded-[7px]"
} px-2 ${
  // design-allow spacing: preserve the compact Add menu's item height on desktop.
  "py-[7px]"
} text-left text-sm font-medium md:min-h-0 ${pageInkText} ${pageRowHoverBg}`;

/** The Plan view's Gantt chart (`features/issue-page/plan-filter/GanttChart.tsx`): a row's
 *  planned bar, the step's tint inside a solid rule of the step's colour; its actual bar, solid in
 *  the step's colour; its overrun from its planned end to now in the page's orange; the now line
 *  in the ink. An arrow between two rows is a stroke: the quiet grey, the step's colour while one
 *  of its rows holds the focus, and the page's orange, dashed, where the actual times break its
 *  order. The due mark is a dashed rule of the ink (`pageInkBorder`) and the axis's faint lines
 *  `pageGuideLineBg`. Each shape stands beside words that say what it shows - the row's facts,
 *  its actual times, its overrun and its warning, its reason, the head row's ticks, "Now" and
 *  "Due" - so none is the only thing that says it.
 *
 *  Forced colours force a background to the opposite of the text colour, so a shape drawn by its
 *  background alone would paint like the track it stands on, and every stroke alike. The actual
 *  bar and the now line take the system's text colour there, and the overrun and the warning
 *  arrow its highlight: system colours, which forced colours keep. The planned bar keeps its
 *  rule, which forced colours paint in the text colour. */
export const pageGanttPlanned = "border-page-step bg-page-step-tint";
export const pageGanttActual = "bg-page-step forced-colors:bg-[CanvasText]";
export const pageGanttOverrun = "bg-page-waiting forced-colors:bg-[Highlight]";
export const pageGanttNow = "bg-page-ink forced-colors:bg-[CanvasText]";
export const pageGanttLink = "stroke-page-quiet";
export const pageGanttLinkFocused = "stroke-page-step";
export const pageGanttLinkWarning = "stroke-page-waiting forced-colors:stroke-[Highlight]";

for (const ground of ["page-paper", "page-pane"] as const) {
  for (const ink of ["page-ink", "page-words", "page-muted", "page-quiet"] as const) {
    registerText(`${ink} text on ${ground}`, pageColor(ink), pageColor(ground));
  }
}
registerText("page-paper text on page-ink", pageColor("page-paper"), pageColor("page-ink"));
registerText("page-ink text on page-mark", pageColor("page-ink"), pageColor("page-mark"));
registerText("page-muted text on page-mark", pageColor("page-muted"), pageColor("page-mark"));
registerText("page-quiet twisty on page-mark", pageColor("page-quiet"), pageColor("page-mark"), 3);
for (const kind of [
  "page-agent",
  "page-check",
  "page-child",
  "page-decision",
  "page-failed",
  "page-in-progress",
  "page-issue",
  "page-lens",
  "page-not-run",
  "page-passed",
  "page-question",
  "page-statement",
  "page-step",
] as const) {
  registerText(`${kind} text on page-paper`, pageColor(kind), pageColor("page-paper"));
}
for (const [kind, tint] of [
  ["page-check", "page-check-tint"],
  ["page-decision", "page-decision-tint"],
  ["page-lens", "page-lens-tint"],
  ["page-person", "page-person-tint"],
  ["page-question", "page-question-tint"],
  ["page-statement", "page-statement-tint"],
  ["page-step", "page-step-tint"],
  ["page-waiting-text", "page-waiting-tint"],
] as const) {
  registerText(`${kind} text on ${tint}`, pageColor(kind), pageColor(tint));
}
for (const ground of ["page-waiting-text", "page-question", "page-failed"] as const) {
  registerText(`page-paper text on ${ground}`, pageColor("page-paper"), pageColor(ground));
}
registerText(
  "page-ink text on page-waiting-tint",
  pageColor("page-ink"),
  pageColor("page-waiting-tint")
);
registerText(
  "page-waiting-text text on page-paper",
  pageColor("page-waiting-text"),
  pageColor("page-paper")
);
registerText(
  "page-quiet text on page-waiting-tint",
  pageColor("page-quiet"),
  pageColor("page-waiting-tint")
);
for (const kind of [
  "page-check",
  "page-child-text",
  "page-decision",
  "page-failed",
  "page-issue",
  "page-not-run",
  "page-passed",
  "page-question",
  "page-statement",
  "page-step",
  "page-waiting-text",
] as const) {
  registerText(`${kind} text on page-pane`, pageColor(kind), pageColor("page-pane"));
}
registerText(
  "page-child-text text on page-paper",
  pageColor("page-child-text"),
  pageColor("page-paper")
);
for (const kind of ["page-statement", "page-decision", "page-child-text", "page-failed"] as const) {
  registerText(`${kind} text on page-mark`, pageColor(kind), pageColor("page-mark"));
}
for (const ground of ["page-paper", "page-pane"] as const) {
  for (const bullet of ["page-question", "page-person", "page-issue", "page-waiting"] as const) {
    registerText(`${bullet} bullet on ${ground}`, pageColor(bullet), pageColor(ground), 3);
  }
}

registerText("page-muted text on page-mark", pageColor("page-muted"), pageColor("page-mark"));
registerText("page-muted text on page-hair", pageColor("page-muted"), pageColor("page-hair"));

export const iconRailBg = "bg-icon-rail";
export const iconRailText = "text-icon-rail-text";
export const iconRailHoverBg = "hover:bg-icon-rail-active";
export const iconRailActive =
  "bg-icon-rail-active text-on-accent shadow-[inset_3px_0_0_var(--color-icon-rail-accent)]";
export const iconRailAccentBg = "bg-icon-rail-accent";
registerText("icon rail text", pageColor("icon-rail-text"), pageColor("icon-rail"));
registerText("icon rail current entry", THEME_COLORS["on-accent"], pageColor("icon-rail-active"));
registerText("icon rail text on hover", pageColor("icon-rail-text"), pageColor("icon-rail-active"));
registerText("icon rail accent", pageColor("icon-rail-accent"), pageColor("icon-rail"), 3);

export const backdrop40 = "bg-backdrop/40";
export const backdrop80 = "bg-backdrop/80";
export const detailsBackdrop25 = "bg-details-scrim";

export const bgTransparent = "bg-transparent";

export const activeTabIndicatorBorder = "border-focus";
export const activeTabIndicatorText = "text-link";

export const errorCodeBlockBg = "bg-code-error";
export const errorCodeBlockText = "text-code-error-ink";

// design-allow focus: the artifact highlight is a selection cue independent of keyboard focus.
export const highlightRing = "ring-2 ring-quote-accent";

export const referencePillBorder = "border-reference-line";

export const newDividerLine = "bg-callout-info-line";

export const progressBarFill = "bg-focus";

export const switchOnBg = "bg-switch-on";
export const switchOffBg = "bg-line-strong";
export const switchThumbBg = "bg-on-accent";
export const brushBand = "border-quote-accent/70 bg-quote-accent/15";

export const answerChart = {
  bar: "fill-focus",
  point: "fill-focus",
  line: "stroke-focus",
  grid: "stroke-line",
  axis: "stroke-line-strong",
  label: "fill-ink-muted-strong",
  band: "fill-surface-muted",
  ring: "stroke-ink-primary",
} as const;

function isThemeToken(token: string): token is keyof typeof THEME_COLORS {
  return Object.hasOwn(THEME_COLORS, token);
}

function fillColor(className: string): ColorPair {
  const token = className.slice("fill-".length);
  if (!className.startsWith("fill-") || !isThemeToken(token)) {
    throw new Error(`${className} is no fill class of a THEME_COLORS token`);
  }
  return THEME_COLORS[token];
}

registerText(
  "command bar chart labels on their band",
  fillColor(answerChart.label),
  fillColor(answerChart.band)
);

export const scrollFadeTrailing =
  "[mask-image:linear-gradient(to_right,var(--color-white)_calc(100%-32px),transparent)]";

export const STALE_BLOCK_BORDER = THEME_COLORS["warning-line"];
export const staleBlockMark = "border-l-2 border-dashed border-l-warning-line pl-2";
registerText("stale block rule on surface", STALE_BLOCK_BORDER, SURFACE, 3);
registerText("stale block rule on canvas", STALE_BLOCK_BORDER, CANVAS, 3);

export const CHANGED_SINCE_READ_BG = THEME_COLORS["callout-info"];
export const changedSinceReadMark = "bg-callout-info";
registerText("primary text on a changed-since-read block", TEXT_PRIMARY, CHANGED_SINCE_READ_BG);
registerText("secondary text on a changed-since-read block", TEXT_SECONDARY, CHANGED_SINCE_READ_BG);
