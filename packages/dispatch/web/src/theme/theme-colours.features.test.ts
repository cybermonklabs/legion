import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type ThemeTokenDeclaration,
  themeTokenDeclarations,
} from "@legion/design/checks/built-css-tokens";
import {
  type CssBlock,
  DARK_SCHEME_PRELUDE,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import { COLOR_FAMILIES } from "@legion/design/checks/raw-color-pattern";
import { stripComments } from "@legion/design/checks/strip-comments";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import {
  type ColourTables,
  colourEntries,
  exportClassStrings,
  exportedNames,
  type LightBlock,
  type SwatchNames,
  swatchNames,
  swatchTokenProblemsIn,
  tokenProblemsIn,
} from "@legion/design/testing/theme-colour-readers";
import * as classes from "@legion/design/theme/classes";
import * as palette from "@legion/design/theme/palette";
import { SHEET_COLOR_ROLES, SHEET_COLORS } from "@legion/design/theme/tokens";
import * as classesFeature from "./classes";
import * as featurePalette from "./palette";
import * as shellClassesFeature from "./shell-classes";

/**
 * The colour tokens of the web app's classes, held to the token tables below from both sides:
 * `styles.css` declares each token with its light value in `@theme` (or `@theme static`, which
 * keeps a token whether or not a class names it) and its dark value in the dark scheme's `:root`,
 * and `classes.ts` says which swatch each token renders in each scheme (`THEME_COLORS`), which its
 * `ColorPair` constants and so its contrast checks read. `page-colours.test.ts` holds the issue
 * page's own tokens (`--color-page-*`, `--color-icon-rail*`) and `PAGE_COLORS` the same way.
 *
 * The two modules of classes are held to a baseline: every export name each keeps exporting, and
 * for each colour export each colour it draws in each scheme, so a class string drawn through
 * tokens draws its baseline colours. `styles.css`'s own rules are held to the token each one
 * reads, by selector and property, and its dark scheme to token declarations alone.
 */

const THEME_DIR = import.meta.dir;

const WEB_SRC_ROOT = join(THEME_DIR, "..");

const stylesCss = stylesheetSources(join(WEB_SRC_ROOT, "styles.css"))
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

/** Dispatch class roles: feature swatches or aliases of the sheet's hovered surface. */
const THEME_TOKENS: readonly TokenRow[] = [
  ["switch-on", "sky-600", "sky-500"],
  ["badge-info-hover", "sheet-surface-hover-light", "sheet-surface-hover-dark"],
  ["badge-info-outline", "sky-300", "sky-800"],
  ["badge-info-edge", "sky-200", "sky-800"],
  ["badge-danger-hover", "sheet-surface-hover-light", "sheet-surface-hover-dark"],
  ["diff-removed-ink", "rose-950", "rose-100"],
  ["search-hit-ink", "amber-950", "amber-100"],
  ["success-strong", "emerald-600", "emerald-400"],
  ["diff-added", "emerald-100", "emerald-900"],
  ["diff-added-ink", "emerald-950", "emerald-100"],
  ["status-connected", "emerald-100", "emerald-950"],
  ["chart-empty", "slate-300", "slate-600"],
  ["chart-target", "slate-500", "slate-300"],
  ["reference-line", "sky-300"],
  ["rail-needs-you", "amber-500"],
  ["selection-bar", "neutral-900"],
  ["selection-bar-ink", "neutral-100"],
  ["selection-bar-key-ink", "neutral-300"],
  ["status-triage", "sky-100"],
  ["status-icebox", "sky-200"],
  ["status-backlog", "sky-300"],
  ["status-todo", "sky-400"],
  ["status-in-progress", "sky-500"],
  ["status-testing", "sky-700"],
  ["status-needs-review", "sky-800"],
  ["status-retro", "sky-900"],
  ["status-done", "sky-950"],
  ["status-ink", "sky-950"],
];

/** All shared roles remain in the build, including roles that no class names yet. */
const STATIC_THEME_TOKENS: ReadonlySet<string> = new Set(Object.keys(classes.THEME_COLORS));

/** This app's own class-role tokens no class string names, which `styles.css` declares in its own
 *  `@theme static`: a `ColorPair` constant that only a contrast check of `classes.ts` reads. */
const FEATURE_STATIC_THEME_TOKENS: ReadonlySet<string> = new Set(["status-connected"]);

/** Each exported `ColorPair` constant of `classes.ts` and the class-role token it renders: 6 read
 *  from `FEATURE_COLORS`, 14 read from the package's `THEME_COLORS`, and the 4 aliases
 *  `PROGRESS_TRACK`, `PROGRESS_FILL`, `STATUS_OFFLINE_BG` and `STATUS_OFFLINE_TEXT` of the
 *  package's own constants. */
const COLOR_PAIR_TOKENS: Readonly<Record<string, string>> = {
  CHANGED_SINCE_READ_BG: "callout-info",
  DECISION_UNSURE_BORDER: "warning-line",
  DECISION_UNSURE_TEXT: "warning-ink",
  DIFF_ADDED_BG: "diff-added",
  DIFF_ADDED_TEXT: "diff-added-ink",
  DIFF_REMOVED_BG: "badge-danger-raised",
  DIFF_REMOVED_TEXT: "diff-removed-ink",
  PROGRESS_FILL: "success",
  PROGRESS_FILL_DONE: "success-strong",
  PROGRESS_TRACK: "surface-muted-strong",
  SEARCH_HIT_BG: "badge-warning",
  SEARCH_HIT_TEXT: "search-hit-ink",
  STALE_BLOCK_BORDER: "warning-line",
  STATUS_CONNECTED_BG: "status-connected",
  STATUS_CONNECTED_TEXT: "callout-success-body",
  STATUS_CONNECTING_BG: "badge-warning",
  STATUS_CONNECTING_TEXT: "warning-ink",
  STATUS_OFFLINE_BG: "surface-muted-strong",
  STATUS_OFFLINE_TEXT: "ink-secondary",
  SUGGESTION_ADDED_BG: "callout-success",
  SUGGESTION_ADDED_TEXT: "callout-success-body",
  SUGGESTION_REMOVED_BG: "callout-danger",
  SUGGESTION_REMOVED_TEXT: "badge-danger-ink",
  TRUST_WARNING_BORDER: "warning-line",
};

/** The script-read tokens: those a script reads with `getComputedStyle` (the delivery charts and a
 *  collaborator's presence), in `@theme static`, each a 6-digit hex. */
const SCRIPT_READ_TOKENS: readonly TokenRow[] = [
  ["chart-axis", "#cbd5e1", "#334155"],
  ["chart-label", "#64748b", "#94a3b8"],
  ["chart-split", "#e2e8f0", "#1e293b"],
  ["chart-outline", "#ffffff", "#0f172a"],
  ["chart-deploy", "#22c55e"],
  ["chart-failure", "#ef4444"],
  ["chart-waiting", "#f59e0b"],
  ["series-1", "#38bdf8"],
  ["series-2", "#f472b6"],
  ["series-3", "#a3e635"],
  ["series-4", "#fb923c"],
  ["series-5", "#c084fc"],
  ["series-6", "#facc15"],
  ["series-7", "#2dd4bf"],
  ["series-8", "#f87171"],
  ["series-9", "#818cf8"],
  ["series-10", "#4ade80"],
  ["series-placeholder", "#64748b"],
  ["series-other", "#a8a29e"],
  ["presence-1", "#0284c7"],
  ["presence-2", "#7c3aed"],
  ["presence-3", "#c2410c"],
  ["presence-4", "#047857"],
  ["presence-5", "#be123c"],
  ["presence-6", "#4338ca"],
];

const TINT_TOKENS: readonly TokenRow[] = [
  ["header-shadow", "rgb(28 25 23 / 0.06)"],
  ["composer-shadow", "rgb(28 25 23 / 0.07)"],
  ["margin-shadow", "rgb(28 25 23 / 0.14)"],
  ["menu-shadow", "rgb(28 25 23 / 0.18)"],
  ["details-scrim", "rgb(28 25 23 / 0.25)"],
  ["selection-bar-tint", "rgb(255 255 255 / 0.12)"],
  ["contents-shadow", "rgb(0 0 0 / 0.2)"],
  ["sheet-shadow", "rgb(15 23 42 / 0.08)"],
];

/** The prose tokens: the colours of Markdown's `prose`, in place of `dark:prose-invert`, in
 *  `@theme`. */
const PROSE_TOKENS: readonly TokenRow[] = [
  ["prose-link", "var(--color-accent)"],
  ["prose-counters", "var(--color-slate-500)", "var(--color-slate-400)"],
  ["prose-bullets", "var(--color-slate-300)", "var(--color-slate-600)"],
  ["prose-hr", "var(--color-slate-200)", "var(--color-slate-700)"],
  ["prose-quote-borders", "var(--color-slate-200)", "var(--color-slate-700)"],
  ["prose-kbd", "var(--color-slate-900)", "var(--color-white)"],
  [
    "prose-kbd-shadows",
    "color-mix(in oklab, var(--color-slate-900) 10%, transparent)",
    "rgb(255 255 255 / 10%)",
  ],
  ["prose-code", "var(--color-slate-900)", "var(--color-white)"],
  ["prose-pre-code", "var(--color-slate-200)", "var(--color-slate-300)"],
  ["prose-pre-bg", "var(--color-slate-800)", "rgb(0 0 0 / 50%)"],
  ["prose-th-borders", "var(--color-slate-300)", "var(--color-slate-600)"],
  ["prose-td-borders", "var(--color-slate-200)", "var(--color-slate-700)"],
];

/** The rule tokens: the colours `styles.css`'s own rules read, in `@theme`. */
const RULE_TOKENS: readonly TokenRow[] = [
  ["editor-code-bg", "#f1f5f9", "#1d293d"],
  ["editor-pre-bg", "#0f172b", "#020618"],
  ["editor-pre-ink", "#f1f5f9"],
  ["editor-quote-line", "#cad5e2", "#45556c"],
  ["editor-quote-ink", "#45556c", "#cad5e2"],
  ["editor-table-head-bg", "#f8fafc", "#1d293d"],
  ["doc-active-mark", "#0084d1", "#00bcff"],
  ["block-meta-ink", "#62748e", "#90a1b9"],
  ["block-badge-ink", "#45556c", "#90a1b9"],
  ["search-highlight", "#fee685", "#973c00"],
  ["mark-comment", "var(--color-amber-300)"],
  ["mark-comment-active-line", "var(--color-amber-400)"],
  ["mark-compose-line", "var(--color-amber-500)"],
  ["mark-insert", "var(--color-green-500)"],
  ["mark-delete", "var(--color-red-500)"],
  ["mark-delete-ink", "var(--color-slate-500)"],
];

/** Each colour declaration of `styles.css`'s own rules and the rule token it reads. */
const RULE_READINGS: readonly (readonly [selector: string, property: string, value: string])[] = [
  [":root", "color", "var(--color-root-ink)"],
  [":root", "background", "var(--color-root-canvas)"],
  [".dispatch-doc .proof-editor", "--code-bg", "var(--color-editor-code-bg)"],
  [".dispatch-doc .proof-editor", "--pre-bg", "var(--color-editor-pre-bg)"],
  [".dispatch-doc .proof-editor", "--pre-color", "var(--color-editor-pre-ink)"],
  [".dispatch-doc .proof-editor", "--blockquote-border", "var(--color-editor-quote-line)"],
  [".dispatch-doc .proof-editor", "--blockquote-color", "var(--color-editor-quote-ink)"],
  [
    ":is(.dispatch-doc .milkdown, .dispatch-markdown) :is(th, td)",
    "border",
    "1px solid var(--color-editor-quote-line)",
  ],
  [
    ":is(.dispatch-doc .milkdown, .dispatch-markdown) th",
    "background-color",
    "var(--color-editor-table-head-bg)",
  ],
  [
    ".dispatch-doc .dispatch-mark-active, .dispatch-doc .dispatch-block-active",
    "box-shadow",
    "inset 0 -2px 0 var(--color-doc-active-mark)",
  ],
  [".dispatch-doc .dispatch-change-block", "box-shadow", "inset 2px 0 0 var(--color-dot-success)"],
  [".dispatch-doc .dispatch-change-added", "background-color", "var(--color-diff-added)"],
  [".dispatch-doc .dispatch-change-added", "color", "var(--color-diff-added-ink)"],
  [
    ".dispatch-doc .dispatch-change-removed, .dispatch-doc .dispatch-change-removed-words",
    "background-color",
    "var(--color-badge-danger-raised)",
  ],
  [
    ".dispatch-doc .dispatch-change-removed, .dispatch-doc .dispatch-change-removed-words",
    "color",
    "var(--color-diff-removed-ink)",
  ],
  [
    ".dispatch-doc .mark-comment",
    "background-color",
    "color-mix(in oklab, var(--color-mark-comment) 30%, transparent)",
  ],
  [".dispatch-doc .mark-comment", "border-bottom", "2px solid var(--color-mark-comment)"],
  [
    ".dispatch-doc .mark-comment.mark-active",
    "background-color",
    "color-mix(in oklab, var(--color-mark-comment) 50%, transparent)",
  ],
  [
    ".dispatch-doc .mark-comment.mark-active",
    "border-bottom-color",
    "var(--color-mark-comment-active-line)",
  ],
  [
    ".dispatch-doc .mark-compose-anchor",
    "background-color",
    "color-mix(in oklab, var(--color-mark-comment) 22%, transparent)",
  ],
  [
    ".dispatch-doc .mark-compose-anchor",
    "border-bottom",
    "2px dashed var(--color-mark-compose-line)",
  ],
  [
    ".dispatch-doc .mark-insert",
    "background-color",
    "color-mix(in oklab, var(--color-mark-insert) 25%, transparent)",
  ],
  [".dispatch-doc .mark-insert", "border-bottom", "2px solid var(--color-mark-insert)"],
  [
    ".dispatch-doc .mark-delete",
    "background-color",
    "color-mix(in oklab, var(--color-mark-delete) 20%, transparent)",
  ],
  [".dispatch-doc .mark-delete", "color", "var(--color-mark-delete-ink)"],
  [
    ":is(.dispatch-doc, .dispatch-markdown) [data-proof-block-name]",
    "color",
    "var(--color-block-meta-ink)",
  ],
  [
    ":is(.dispatch-doc, .dispatch-markdown) [data-proof-block-badge]",
    "background-color",
    "var(--color-editor-code-bg)",
  ],
  [
    ":is(.dispatch-doc, .dispatch-markdown) [data-proof-block-badge]",
    "color",
    "var(--color-block-badge-ink)",
  ],
  [
    ":is(.dispatch-doc, .dispatch-markdown) [data-proof-block-title]",
    "color",
    "var(--color-root-ink)",
  ],
  [
    ":is(.dispatch-doc, .dispatch-markdown) [data-proof-block-attributes]",
    "color",
    "var(--color-block-meta-ink)",
  ],
  [".dispatch-doc .milkdown a", "color", "var(--color-prose-link)"],
  [
    ".dispatch-doc ::highlight(dispatch-search)",
    "background-color",
    "var(--color-search-highlight)",
  ],
  [".dispatch-doc ::highlight(dispatch-search)", "color", "var(--color-root-ink)"],
  [".dispatch-markdown", "--tw-prose-links", "var(--color-prose-link)"],
  [".dispatch-markdown", "--tw-prose-counters", "var(--color-prose-counters)"],
  [".dispatch-markdown", "--tw-prose-bullets", "var(--color-prose-bullets)"],
  [".dispatch-markdown", "--tw-prose-hr", "var(--color-prose-hr)"],
  [".dispatch-markdown", "--tw-prose-quote-borders", "var(--color-prose-quote-borders)"],
  [".dispatch-markdown", "--tw-prose-kbd", "var(--color-prose-kbd)"],
  [".dispatch-markdown", "--tw-prose-kbd-shadows", "var(--color-prose-kbd-shadows)"],
  [".dispatch-markdown", "--tw-prose-code", "var(--color-prose-code)"],
  [".dispatch-markdown", "--tw-prose-pre-code", "var(--color-prose-pre-code)"],
  [".dispatch-markdown", "--tw-prose-pre-bg", "var(--color-prose-pre-bg)"],
  [".dispatch-markdown", "--tw-prose-th-borders", "var(--color-prose-th-borders)"],
  [".dispatch-markdown", "--tw-prose-td-borders", "var(--color-prose-td-borders)"],
];

/** Each consumer of a tint token, the mark that names its token in its classes, and where the
 *  classes are read: an export of `classes.ts`, whose class string is the fourth column, or else
 *  a feature file's source without comments. */
const TINT_CONSUMERS: readonly (readonly [
  consumer: string,
  token: string,
  mark: string,
  exportClasses?: string,
])[] = [
  [
    "theme/classes.ts pageComposer.answering",
    "composer-shadow",
    "var(--color-composer-shadow)",
    classesFeature.pageComposer.answering,
  ],
  [
    "theme/classes.ts pageComposer.box",
    "composer-shadow",
    "var(--color-composer-shadow)",
    classesFeature.pageComposer.box,
  ],
  ["theme/classes.ts pageMenu", "menu-shadow", "var(--color-menu-shadow)", classesFeature.pageMenu],
  [
    "theme/classes.ts detailsBackdrop25",
    "details-scrim",
    "bg-details-scrim",
    classesFeature.detailsBackdrop25,
  ],
  [
    "@legion/design/theme/classes splitButtonRule",
    "split-button-rule",
    "bg-split-button-rule",
    classes.splitButtonRule,
  ],
  [
    "theme/classes.ts selectionBarBg",
    "selection-bar-tint",
    "border-selection-bar-tint",
    classesFeature.selectionBarBg,
  ],
  [
    "theme/classes.ts selectionBarKey",
    "selection-bar-tint",
    "bg-selection-bar-tint",
    classesFeature.selectionBarKey,
  ],
  [
    "theme/classes.ts selectionBarButtonHoverBg",
    "selection-bar-tint",
    "hover:bg-selection-bar-tint",
    classesFeature.selectionBarButtonHoverBg,
  ],
  [
    "theme/classes.ts selectionBarShadow",
    "contents-shadow",
    "var(--color-contents-shadow)",
    classesFeature.selectionBarShadow,
  ],
  ["features/issue-page/IssueHeader.tsx", "header-shadow", "var(--color-header-shadow)"],
  ["features/margin/Margin.tsx", "margin-shadow", "var(--color-margin-shadow)"],
  ["features/issue-page/IssueActionsMenu.tsx", "menu-shadow", "var(--color-menu-shadow)"],
  ["features/issue-page/contents-frame.tsx", "contents-shadow", "var(--color-contents-shadow)"],
  ["features/margin/MarginSheet.tsx", "sheet-shadow", "var(--color-sheet-shadow)"],
];

// ------------------------------------------------------------------------------------------
// The baseline exports of the two modules of classes.
// ------------------------------------------------------------------------------------------

/** The baseline export names of Dispatch's `shell-classes.ts`. */
const BASE_SHELL_CLASSES_EXPORTS: readonly string[] = [
  "liveDotBg",
  "stalledDotBorder",
  "offlineDotBorder",
  "unknownDotBorder",
  "statusConnecting",
  "railNeedsYouBadgeBg",
  "railNeedsYouBadgeText",
  "pageInkText",
  "pageMutedText",
  "pageQuietText",
  "pageLineBorder",
  "pageInkFill",
  "pageSegmentDoneBg",
];

/** The baseline export names of Dispatch's `classes.ts`. */
const BASE_CLASSES_EXPORTS: readonly string[] = [
  "issueStatusScale",
  "PROGRESS_TRACK",
  "PROGRESS_FILL",
  "PROGRESS_FILL_DONE",
  "progressTrack",
  "progressFill",
  "progressFillDone",
  "TRUST_WARNING_BORDER",
  "trustWarningBorder",
  "DECISION_UNSURE_TEXT",
  "DECISION_UNSURE_BORDER",
  "decisionUnsureText",
  "decisionUnsureBorder",
  "decisionUnsureAccent",
  "SUGGESTION_ADDED_BG",
  "SUGGESTION_ADDED_TEXT",
  "SUGGESTION_REMOVED_BG",
  "SUGGESTION_REMOVED_TEXT",
  "suggestionAddedBg",
  "suggestionAddedText",
  "suggestionRemovedBg",
  "suggestionRemovedText",
  "DIFF_ADDED_BG",
  "DIFF_ADDED_TEXT",
  "DIFF_REMOVED_BG",
  "DIFF_REMOVED_TEXT",
  "diffAddedBg",
  "diffAddedText",
  "diffRemovedBg",
  "diffRemovedText",
  "SEARCH_HIT_BG",
  "SEARCH_HIT_TEXT",
  "searchHitBg",
  "searchHitText",
  "priorityBadge",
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
  "askUrgencyBlockingBorder",
  "askUrgencyHighBorder",
  "askUrgencyMedBorder",
  "askUrgencyLowBorder",
  "askUrgencyAccent",
  "askBlockTint",
  "unreadDotBg",
  "secondaryButtonGroupHoverBorder",
  "secondaryButtonGroupDisabledText",
  "PAGE_COLORS",
  "pagePaperBg",
  "pageHairBorder",
  "pagePaneBg",
  "pageMarkBg",
  "pageGuideBg",
  "pageInkBg",
  "pageInkBorder",
  "pageHairBg",
  "pageQuestionBg",
  "pagePersonBg",
  "pageIssueBg",
  "pageWaitingBg",
  "pageHeaderControl",
  "pageField",
  "pageStatusProgressText",
  "pageStatusDoneText",
  "pageStatusIdleText",
  "pageWaitingChip",
  "pageLabelChip",
  "pageAvatar",
  "pageSegmentProgressBg",
  "pageSegmentBg",
  "pageRowBorder",
  "pageRowHoverBg",
  "pageFailedText",
  "pageDecisionText",
  "pageWordsText",
  "pageGuideLineBg",
  "pageFocusedRow",
  "pageOwnWordsRule",
  "pageFoldedHalo",
  "pagePointRing",
  "pagePointRingFolded",
  "pagePathRing",
  "pagePathRingFolded",
  "pageKindBullet",
  "pageKindTag",
  "pageStateText",
  "pageComposer",
  "pageSend",
  "pageSendAnswer",
  "pageComposerControl",
  "pageRowActs",
  "pageRowAct",
  "pageRowOption",
  "pageMenu",
  "pageMenuItem",
  "iconRailBg",
  "iconRailText",
  "iconRailHoverBg",
  "iconRailActive",
  "iconRailAccentBg",
  "backdrop80",
  "detailsBackdrop25",
  "referencePillBorder",
  "newDividerLine",
  "progressBarFill",
  "switchOnBg",
  "switchOffBg",
  "switchThumbBg",
  "brushBand",
  "chartBar",
  "STALE_BLOCK_BORDER",
  "staleBlockMark",
  "CHANGED_SINCE_READ_BG",
  "changedSinceReadMark",
];

/**
 * What each colour export of the two modules draws, one entry per colour utility group: its
 * variants (less `dark:`), its property, its light and dark swatch, and its alpha, as
 * `variants:property=light/dark@alpha`, the form `colourEntries` below reads an export's class
 * string into. `detailsBackdrop25`'s scrim is written as the tint token holding its value,
 * `details-scrim`.
 */
const BASE_COLOUR_ENTRIES: Readonly<Record<string, readonly string[]>> = {
  "shell-classes.ts › liveDotBg": ["bg=success"],
  "shell-classes.ts › offlineDotBorder": ["border=text-muted"],
  "shell-classes.ts › pageInkFill": ["bg=page-ink/slate-100", "text=page-paper/slate-950"],
  "shell-classes.ts › pageInkText": ["text=page-ink/slate-100"],
  "shell-classes.ts › pageLineBorder": ["border=page-line/slate-800"],
  "shell-classes.ts › pageMutedText": ["text=page-muted/slate-300"],
  "shell-classes.ts › pageQuietText": ["text=page-quiet/slate-400"],
  "shell-classes.ts › pageSegmentDoneBg": ["bg=page-passed/green-400"],
  "shell-classes.ts › railNeedsYouBadgeBg": ["bg=sheet-attention-dark/sheet-attention-dark"],
  "shell-classes.ts › railNeedsYouBadgeText": ["text=sheet-bg-dark/sheet-bg-dark"],
  "shell-classes.ts › stalledDotBorder": ["border=progress"],
  "shell-classes.ts › statusConnecting.bg": ["bg=attention-tint"],
  "shell-classes.ts › statusConnecting.text": ["text=progress"],
  "shell-classes.ts › unknownDotBorder": ["border=text-muted"],
  "classes.ts › approvalPill.approved": ["border=success", "text=success"],
  "classes.ts › approvalPill.awaiting": ["border=progress", "text=progress"],
  "classes.ts › approvalPill.changes_requested": ["border=danger", "text=danger"],
  "classes.ts › approvalPill.draft": ["border=border-strong", "text=text-muted"],
  "classes.ts › approvalPill.stale": ["border=progress", "text=progress"],
  "classes.ts › askBlockTint.blocking": ["bg=surface"],
  "classes.ts › askBlockTint.high": ["bg=attention-tint"],
  "classes.ts › askBlockTint.low": ["bg=bg"],
  "classes.ts › askBlockTint.med": ["bg=surface-hover"],
  "classes.ts › askUrgencyAccent.blocking": ["border-l=danger"],
  "classes.ts › askUrgencyAccent.high": ["border-l=progress"],
  "classes.ts › askUrgencyAccent.low": ["border-l=text-muted"],
  "classes.ts › askUrgencyAccent.med": ["border-l=accent"],
  "classes.ts › askUrgencyBlockingBorder": ["border-l=danger"],
  "classes.ts › askUrgencyHighBorder": ["border-l=progress"],
  "classes.ts › askUrgencyLowBorder": ["border-l=text-muted"],
  "classes.ts › askUrgencyMedBorder": ["border-l=accent"],
  "classes.ts › backdrop80": ["bg=sheet-bg-dark/sheet-bg-dark@80"],
  "classes.ts › brushBand": ["bg=accent@15", "border=accent@70"],
  "classes.ts › changedSinceReadMark": ["bg=surface-hover"],
  "classes.ts › chartBar.neutral": ["fill=accent"],
  "classes.ts › chartBar.met": ["fill=success"],
  "classes.ts › chartBar.missed": ["fill=danger"],
  "classes.ts › chartBar.neutralFaint": ["fill=accent"],
  "classes.ts › chartBar.metFaint": ["fill=success"],
  "classes.ts › chartBar.missedFaint": ["fill=danger"],
  "classes.ts › chartBar.empty": ["fill=slate-300/slate-600"],
  "classes.ts › chartBar.targetLine": ["stroke=slate-500/slate-300"],
  "classes.ts › connectionDotConnected": ["bg=success"],
  "classes.ts › connectionDotConnecting": ["bg=progress"],
  "classes.ts › connectionDotFailed": ["bg=danger"],
  "classes.ts › connectionDotOffline": ["bg=text-muted"],
  "classes.ts › decisionUnsureAccent": ["border-l=progress", "text=progress"],
  "classes.ts › decisionUnsureBorder": ["border-l=progress"],
  "classes.ts › decisionUnsureText": ["text=progress"],
  "classes.ts › detailsBackdrop25": ["bg=details-scrim/details-scrim"],
  "classes.ts › diffAddedBg": ["bg=emerald-100/emerald-900"],
  "classes.ts › diffAddedText": ["text=emerald-950/emerald-100"],
  "classes.ts › diffRemovedBg": ["bg=surface-hover"],
  "classes.ts › diffRemovedText": ["text=rose-950/rose-100"],
  "classes.ts › iconRailAccentBg": ["bg=icon-rail-accent/icon-rail-accent"],
  "classes.ts › iconRailActive": ["bg=icon-rail-active/icon-rail-active", "text=white/white"],
  "classes.ts › iconRailBg": ["bg=icon-rail/icon-rail"],
  "classes.ts › iconRailHoverBg": ["hover:bg=icon-rail-active/icon-rail-active"],
  "classes.ts › iconRailText": ["text=icon-rail-text/icon-rail-text"],
  "classes.ts › issueStatusScale.triage": ["bg=sky-100/sky-100", "text=sky-950/sky-950"],
  "classes.ts › issueStatusScale.icebox": ["bg=sky-200/sky-200", "text=sky-950/sky-950"],
  "classes.ts › issueStatusScale.backlog": ["bg=sky-300/sky-300", "text=sky-950/sky-950"],
  "classes.ts › issueStatusScale.todo": ["bg=sky-400/sky-400", "text=sky-950/sky-950"],
  "classes.ts › issueStatusScale.in_progress": ["bg=sky-500/sky-500", "text=sky-950/sky-950"],
  "classes.ts › issueStatusScale.testing": ["bg=sky-700/sky-700", "text=white/white"],
  "classes.ts › issueStatusScale.needs_review": ["bg=sky-800/sky-800", "text=white/white"],
  "classes.ts › issueStatusScale.retro": ["bg=sky-900/sky-900", "text=white/white"],
  "classes.ts › issueStatusScale.done": ["bg=sky-950/sky-950", "text=white/white"],
  "classes.ts › newDividerLine": ["bg=accent"],
  "classes.ts › pageAvatar": ["bg=page-ink/slate-100", "text=page-paper/slate-950"],
  "classes.ts › pageComposer.answering": [
    "border=page-waiting/orange-400",
    "focus-within:border=page-waiting/orange-400",
  ],
  "classes.ts › pageComposer.box": [
    "bg=page-paper/slate-950",
    "border=page-hair/slate-700",
    "focus-within:border=page-ink/slate-100",
  ],
  "classes.ts › pageComposer.chipOff.ask": [
    "bg=page-paper/slate-950",
    "border=page-question/blue-400",
    "text=page-question/blue-400",
  ],
  "classes.ts › pageComposer.chipOff.comment": [
    "bg=page-paper/slate-950",
    "border=page-ink/slate-100",
    "text=page-ink/slate-100",
  ],
  "classes.ts › pageComposer.chipOn.ask": [
    "bg=page-question/blue-400",
    "border=page-question/blue-400",
    "text=page-paper/slate-950",
  ],
  "classes.ts › pageComposer.chipOn.comment": [
    "bg=page-ink/slate-100",
    "border=page-ink/slate-100",
    "text=page-paper/slate-950",
  ],
  "classes.ts › pageComposer.field": [
    "bg=transparent/transparent",
    "placeholder:text=page-quiet/slate-400",
    "text=page-ink/slate-100",
  ],
  "classes.ts › pageComposer.option": [
    "aria-pressed:bg=page-waiting-tint/orange-950",
    "aria-pressed:text=page-ink/slate-100",
    "border=page-waiting/orange-400",
    "text=page-waiting-text/orange-300",
  ],
  "classes.ts › pageComposer.target": ["bg=page-pane/slate-900", "text=page-muted/slate-300"],
  "classes.ts › pageComposer.targetAnswering": [
    "bg=page-waiting-tint/orange-950",
    "text=page-waiting-text/orange-300",
  ],
  "classes.ts › pageComposer.targetClear": ["text=page-quiet/slate-400"],
  "classes.ts › pageDecisionText": ["text=page-decision/violet-400"],
  "classes.ts › pageFailedText": ["text=page-failed/red-400"],
  "classes.ts › pageField": [
    "bg=page-paper/slate-950",
    "border=page-hair/slate-700",
    "focus:border=page-ink/slate-100",
    "placeholder:text=page-quiet/slate-400",
    "text=page-ink/slate-100",
  ],
  "classes.ts › pageFocusedRow": ["bg=page-pane/slate-900"],
  "classes.ts › pageGuideBg": ["bg=page-guide/slate-800"],
  "classes.ts › pageGuideLineBg": ["bg=page-line/slate-800"],
  "classes.ts › pageHairBg": ["bg=page-hair/slate-700"],
  "classes.ts › pageHairBorder": ["border=page-hair/slate-700"],
  "classes.ts › pageHeaderControl": [
    "bg=page-paper/slate-950",
    "border=page-line/slate-800",
    "focus-visible:ring=accent",
    "text=page-muted/slate-300",
  ],
  "classes.ts › pageInkBg": ["bg=page-ink/slate-100"],
  "classes.ts › pageInkBorder": ["border=page-ink/slate-100"],
  "classes.ts › pageIssueBg": ["bg=page-issue/stone-300"],
  "classes.ts › pageKindBullet.agent": ["bg=page-bullet/slate-500"],
  "classes.ts › pageKindBullet.check": ["bg=page-check/indigo-400"],
  "classes.ts › pageKindBullet.child": ["bg=page-child/pink-400"],
  "classes.ts › pageKindBullet.context": ["bg=page-hair/slate-700"],
  "classes.ts › pageKindBullet.decision": ["bg=page-decision/violet-400"],
  "classes.ts › pageKindBullet.issue": ["bg=page-issue/stone-300"],
  "classes.ts › pageKindBullet.person": ["bg=page-ink/slate-100"],
  "classes.ts › pageKindBullet.question": ["bg=page-question/blue-400"],
  "classes.ts › pageKindBullet.statement": ["bg=page-statement/teal-400"],
  "classes.ts › pageKindBullet.step": ["bg=page-step/amber-400"],
  "classes.ts › pageKindTag.agent": ["text=page-quiet/slate-400"],
  "classes.ts › pageKindTag.check": ["text=page-check/indigo-400"],
  "classes.ts › pageKindTag.child": ["text=pink-700/pink-400"],
  "classes.ts › pageKindTag.context": ["text=page-quiet/slate-400"],
  "classes.ts › pageKindTag.decision": ["text=page-decision/violet-400"],
  "classes.ts › pageKindTag.issue": ["text=page-issue/stone-300"],
  "classes.ts › pageKindTag.person": ["text=page-ink/slate-100"],
  "classes.ts › pageKindTag.question": ["text=page-question/blue-400"],
  "classes.ts › pageKindTag.statement": ["text=page-statement/teal-400"],
  "classes.ts › pageKindTag.step": ["text=page-step/amber-400"],
  "classes.ts › pageLabelChip": [
    "bg=page-pane/slate-900",
    "border=page-hair/slate-700",
    "text=page-muted/slate-300",
  ],
  "classes.ts › pageMarkBg": ["bg=page-mark/slate-800"],
  "classes.ts › pageMenu": ["bg=page-paper/slate-950", "border=page-hair/slate-700"],
  "classes.ts › pageMenuItem": ["hover:bg=page-mark/slate-800", "text=page-ink/slate-100"],
  "classes.ts › pagePaneBg": ["bg=page-pane/slate-900"],
  "classes.ts › pagePaperBg": ["bg=page-paper/slate-950"],
  "classes.ts › pagePathRing": ["outline=page-bullet/slate-500"],
  "classes.ts › pagePathRingFolded": ["outline=page-bullet/slate-500"],
  "classes.ts › pagePersonBg": ["bg=page-ink/slate-100"],
  "classes.ts › pagePointRing": ["outline=page-quiet/slate-400"],
  "classes.ts › pagePointRingFolded": ["outline=page-quiet/slate-400"],
  "classes.ts › pageQuestionBg": ["bg=page-question/blue-400"],
  "classes.ts › pageRowAct": ["hover:text=page-ink/slate-100"],
  "classes.ts › pageRowActs": ["text=page-muted/slate-300"],
  "classes.ts › pageRowBorder": ["border=page-line/slate-800"],
  "classes.ts › pageRowHoverBg": ["hover:bg=page-mark/slate-800"],
  "classes.ts › pageRowOption": [
    "aria-pressed:bg=page-waiting-tint/orange-950",
    "aria-pressed:text=page-ink/slate-100",
    "hover:bg=page-waiting-tint/orange-950",
  ],
  "classes.ts › pageSegmentBg": ["bg=page-hair/slate-700"],
  "classes.ts › pageSegmentProgressBg": ["bg=page-in-progress/blue-400"],
  "classes.ts › pageSend": [
    "bg=page-ink/slate-100",
    "focus-visible:ring=accent",
    "refused:bg=page-hair/slate-700",
    "refused:text=page-muted/slate-300",
    "text=page-paper/slate-950",
  ],
  "classes.ts › pageSendAnswer": [
    "bg=page-waiting-text/orange-300",
    "focus-visible:ring=accent",
    "refused:bg=page-hair/slate-700",
    "refused:text=page-muted/slate-300",
    "text=page-paper/slate-950",
  ],
  "classes.ts › pageStateText.decision": ["text=page-decision/violet-400"],
  "classes.ts › pageStateText.failed": ["text=page-failed/red-400"],
  "classes.ts › pageStateText.notRun": ["text=page-not-run/gray-400"],
  "classes.ts › pageStateText.passed": ["text=page-passed/green-400"],
  "classes.ts › pageStateText.quiet": ["text=page-quiet/slate-400"],
  "classes.ts › pageStateText.waiting": ["text=page-waiting-text/orange-300"],
  "classes.ts › pageStatusDoneText": ["text=page-passed/green-400"],
  "classes.ts › pageStatusIdleText": ["text=page-not-run/gray-400"],
  "classes.ts › pageStatusProgressText": ["text=page-in-progress/blue-400"],
  "classes.ts › pageWaitingBg": ["bg=page-waiting/orange-400"],
  "classes.ts › pageWaitingChip": [
    "bg=page-waiting-tint/orange-950",
    "border=page-waiting/orange-400",
    "text=page-waiting-text/orange-300",
  ],
  "classes.ts › pageWordsText": ["text=page-words/slate-200"],
  "classes.ts › progressBarFill": ["bg=accent"],
  "classes.ts › progressFill": ["bg=success"],
  "classes.ts › progressFillDone": ["bg=emerald-600/emerald-400"],
  "classes.ts › progressTrack": ["bg=surface-hover"],
  "classes.ts › referencePillBorder": ["border=sky-300/sky-300"],
  "classes.ts › searchHitBg": ["bg=attention-tint"],
  "classes.ts › searchHitText": ["text=amber-950/amber-100"],
  "classes.ts › secondaryButtonGroupDisabledText": ["group-refused:text=text-muted"],
  "classes.ts › secondaryButtonGroupHoverBorder": ["group-not-refused:group-hover:border=accent"],
  "classes.ts › staleBlockMark": ["border-l=progress"],
  "classes.ts › suggestionAddedBg": ["bg=surface"],
  "classes.ts › suggestionAddedText": ["text=success"],
  "classes.ts › suggestionRemovedBg": ["bg=surface"],
  "classes.ts › suggestionRemovedText": ["text=danger"],
  "classes.ts › switchOffBg": ["bg=border-strong"],
  "classes.ts › switchOnBg": ["bg=sky-600/sky-500"],
  "classes.ts › switchThumbBg": ["bg=white/white"],
  "classes.ts › trustWarningBorder": ["border=progress"],
  "classes.ts › unreadDotBg": ["bg=accent"],
};

// ------------------------------------------------------------------------------------------
// Reading `styles.css`'s token declarations and its rules.
// ------------------------------------------------------------------------------------------

const THEME_PRELUDE = /^@theme(?:\s+static)?$/;

/** The issue page's tokens, which `page-colours.test.ts` holds. */
const PAGE_TOKEN = /^--color-(?:page-|icon-rail)/;

const TOP_LEVEL_BLOCKS = topLevelBlocks(withoutComments(stylesCss));

/** Each `--color-*` declaration of a top-level `@theme` or `@theme static` block, and of the
 *  `:root` of a top-level dark-scheme block, in the order written, its value collapsed. */
const TOKEN_DECLARATIONS: readonly ThemeTokenDeclaration[] = themeTokenDeclarations(stylesCss).map(
  (declaration) => ({ ...declaration, value: collapsed(declaration.value) })
);

const tokenProblems = tokenProblemsIn(TOKEN_DECLARATIONS);
const swatchTokenProblems = swatchTokenProblemsIn(TOKEN_DECLARATIONS, [
  ...Object.values(palette),
  ...Object.values(featurePalette),
]);

/** The block `styles.css` declares the class-role token `token`'s light value in. */
function themeBlockOf(token: string): LightBlock {
  return STATIC_THEME_TOKENS.has(token) || FEATURE_STATIC_THEME_TOKENS.has(token)
    ? "@theme static"
    : "@theme";
}

/** Read sheet aliases as well as Dispatch's direct Tailwind swatches in both schemes. */
function themeTokenProblems([token, light, dark]: TokenRow): string[] {
  return swatchTokenProblems(token, themeBlockOf(token), light, dark);
}

// ------------------------------------------------------------------------------------------
// Reading `classes.ts`'s colour tables.
// ------------------------------------------------------------------------------------------

/** Shared `THEME_COLORS` and Dispatch `FEATURE_COLORS`: each role's swatch names in both schemes. */
const THEME_COLOR_NAMES: ReadonlyMap<string, SwatchNames> = new Map(
  Object.entries({ ...classes.THEME_COLORS, ...classesFeature.FEATURE_COLORS }).map(
    ([token, pair]) => [token, { dark: pair.dark.name, light: pair.light.name }]
  )
);

/** The package's `THEME_COLORS`: each shared class-role token's colour pair. */
const SHARED_THEME_COLORS: ReadonlyMap<string, classes.ColorPair> = new Map(
  Object.entries(classes.THEME_COLORS)
);

/** A shared class-role token's row, read from the package's `THEME_COLORS`, which the package's
 *  own test holds to its class-role table; a token fixed in both schemes has no dark value. */
function sharedThemeRow(token: string): TokenRow | undefined {
  const pair = SHARED_THEME_COLORS.get(token);
  if (pair === undefined) return undefined;
  const light = pair.light.name;
  return [token, light, pair.dark.name === light ? undefined : pair.dark.name];
}

/** The package's `THEME_TINTS` and Dispatch's `FEATURE_TINTS`: the tint tokens a class names,
 *  which no swatch renders. */
const THEME_TINT_NAMES: ReadonlySet<string> = new Set<string>([
  ...classes.THEME_TINTS,
  ...classesFeature.FEATURE_TINTS,
]);

const PAGE_COLOR_NAMES: ReadonlyMap<string, SwatchNames> = new Map(
  Object.entries(classesFeature.PAGE_COLORS).map(([token, pair]) => [
    token,
    { dark: pair.dark.name, light: pair.light.name },
  ])
);

// ------------------------------------------------------------------------------------------
// Reading the colours of a class string.
// ------------------------------------------------------------------------------------------

/** Each module of classes, and the branches its function exports are read with. */
const MODULES = [
  ["shell-classes.ts", shellClassesFeature, undefined],
  ["classes.ts", classesFeature, undefined],
] as const;

/** A problem for each function export of the two modules of classes with no branches pinned to
 *  read it, whose class strings `exportClassStrings` cannot read. */
function unpinnedFunctionExports(): string[] {
  return MODULES.flatMap(([file, module, branches]) =>
    Object.entries(module)
      .filter(([name, value]) => typeof value === "function" && branches?.[name] === undefined)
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
    expect(THEME_TOKENS.filter(([, , dark]) => dark !== undefined)).toHaveLength(13);
    expect(THEME_TOKENS).toHaveLength(28);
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
    for (const token of Object.keys(classesFeature.FEATURE_COLORS)) {
      if (!tokens.has(token))
        problems.push(`THEME_COLORS has "${token}", which the table has no row for`);
    }
    expect(problems).toEqual([]);
  });

  test("every exported ColorPair constant in classes.ts derives from FEATURE_COLORS or the package's THEME_COLORS and matches styles.css light and dark declarations", () => {
    const rows = new Map(THEME_TOKENS.map((row) => [row[0], row] as const));
    const featureColors: ReadonlyMap<string, classes.ColorPair> = new Map(
      Object.entries(classesFeature.FEATURE_COLORS)
    );
    const problems: string[] = [];
    for (const [constant, token] of Object.entries(COLOR_PAIR_TOKENS)) {
      // A Dispatch role's row is the table above's, held to its pair in `FEATURE_COLORS`; a shared
      // role's row is its pair in the package's `THEME_COLORS`.
      const feature = featureColors.get(token);
      const row = feature === undefined ? sharedThemeRow(token) : rows.get(token);
      if (row === undefined) {
        problems.push(
          feature === undefined
            ? `${constant}: pinned to ${token}, which neither FEATURE_COLORS nor THEME_COLORS has`
            : `${constant}: pinned to ${token}, which the class-role table has no row for`
        );
        continue;
      }
      const names = swatchNames(Reflect.get(classesFeature, constant));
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
      if (
        feature !== undefined &&
        (feature.light.name !== names.light || feature.dark.name !== names.dark)
      ) {
        problems.push(
          `${constant} is ${names.light}/${names.dark}, FEATURE_COLORS["${token}"] is ${feature.light.name}/${feature.dark.name}`
        );
      }
      problems.push(...themeTokenProblems(row).map((problem) => `${constant}: ${problem}`));
    }
    for (const [name, value] of Object.entries(classesFeature)) {
      if (swatchNames(value) !== undefined && !Object.hasOwn(COLOR_PAIR_TOKENS, name)) {
        problems.push(`${name}: an exported colour pair no class-role token is pinned for`);
      }
    }
    expect(Object.keys(COLOR_PAIR_TOKENS)).toHaveLength(24);
    expect(problems).toEqual([]);
  });
  test("every script-read, tint, prose, and CSS-rule token matches styles.css light and dark declarations", () => {
    expect(
      [SCRIPT_READ_TOKENS, TINT_TOKENS, PROSE_TOKENS, RULE_TOKENS].map(({ length }) => length)
    ).toEqual([25, 8, 12, 16]);
    const problems = [
      ...SCRIPT_READ_TOKENS.flatMap(([token, light, dark]) =>
        tokenProblems(token, "@theme static", light, dark)
      ),
      ...[...TINT_TOKENS, ...PROSE_TOKENS, ...RULE_TOKENS].flatMap(([token, light, dark]) =>
        tokenProblems(token, "@theme", light, dark)
      ),
    ];
    expect(problems).toEqual([]);
  });

  test("root colours inherit the sheet roles without independent dark overrides", () => {
    expect(tokenProblems("root-ink", "@theme static", "var(--color-text)", undefined)).toEqual([]);
    expect(tokenProblems("root-canvas", "@theme static", "var(--color-bg)", undefined)).toEqual([]);
  });

  test("no unmapped, duplicate, or extra non-page --color-* token exists in styles.css", () => {
    const expected = new Map<string, { block: LightBlock; dark: boolean }>();
    for (const [token, pair] of Object.entries(classes.THEME_COLORS)) {
      expected.set(`--color-${token}`, {
        block: themeBlockOf(token),
        dark:
          SHEET_COLOR_ROLES.some((role) => role === token) && pair.light.name !== pair.dark.name,
      });
    }
    for (const token of ["root-ink", "root-canvas"]) {
      expected.set(`--color-${token}`, { block: "@theme static", dark: false });
    }
    for (const [token, , dark] of THEME_TOKENS) {
      expected.set(`--color-${token}`, { block: themeBlockOf(token), dark: dark !== undefined });
    }
    for (const [token, , dark] of SCRIPT_READ_TOKENS) {
      expected.set(`--color-${token}`, { block: "@theme static", dark: dark !== undefined });
    }
    for (const [token, , dark] of [...TINT_TOKENS, ...PROSE_TOKENS, ...RULE_TOKENS]) {
      expected.set(`--color-${token}`, { block: "@theme", dark: dark !== undefined });
    }
    const problems: string[] = [];
    const seen = new Map<string, number>();
    for (const { block, property: name, value } of TOKEN_DECLARATIONS) {
      if (PAGE_TOKEN.test(name)) continue;
      const scheme = block === "dark :root" ? "dark" : "light";
      const key = `${name} (${scheme})`;
      seen.set(key, (seen.get(key) ?? 0) + 1);
      const row = expected.get(name);
      if (row === undefined) {
        problems.push(`${name}: ${value} in ${block}, which no table maps`);
      } else if (block === "dark :root" && !row.dark) {
        problems.push(
          `${name}: ${value} in ${block}, a token the table holds fixed in both schemes`
        );
      } else if (block !== "dark :root" && block !== row.block) {
        problems.push(`${name}: in ${block}, the table has it in ${row.block}`);
      }
    }
    for (const [key, count] of seen) {
      if (count > 1) problems.push(`${key}: declared ${count} times`);
    }
    expect(problems).toEqual([]);
  });

  test("each tint consumer draws its assigned tint token", () => {
    expect(TINT_CONSUMERS).toHaveLength(14);
    const problems: string[] = [];
    for (const [consumer, token, mark, exportClasses] of TINT_CONSUMERS) {
      const text =
        exportClasses ??
        stripComments(readFileSync(join(WEB_SRC_ROOT, consumer), "utf8"), consumer);
      if (!text.includes(mark)) problems.push(`${consumer}: names no ${mark}, its token ${token}`);
      for (const [other] of TINT_TOKENS) {
        if (other !== token && text.includes(other)) {
          problems.push(`${consumer}: names ${other}, its token is ${token}`);
        }
      }
    }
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
          const role = Object.entries(SHEET_COLORS).find(([name]) => name === token)?.[1];
          if (role === undefined) throw new Error(`No expected sheet role for ${token}`);
          return `=${role.pair.light.name}/${role.pair.dark.name}${alpha ?? ""}`;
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
      const theme = THEME_TOKENS.find(([name]) => name === token) ?? sharedThemeRow(token);
      const tint = TINT_TOKENS.find(([name]) => name === token);
      if (theme !== undefined) problems.push(...themeTokenProblems(theme));
      else if (tint !== undefined)
        problems.push(...tokenProblems(token, "@theme", tint[1], tint[2]));
      else problems.push(`${token}: a token a class reads that no class-role or tint row holds`);
    }
    expect(problems).toEqual([]);
  });

  test("no stock Tailwind palette var() outside @theme and dark :root", () => {
    const stock = new RegExp(
      `var\\(\\s*--color-(?:(?:${COLOR_FAMILIES.join("|")})-\\d{2,3}|white|black)\\s*[,)]`,
      "g"
    );
    const problems: string[] = [];
    const scan = (blocks: readonly CssBlock[], around: readonly string[]): void => {
      for (const block of blocks) {
        const prelude = collapsed(block.prelude);
        const name = [...around, prelude].join(" { ") + " }".repeat(around.length);
        if (around.length === 0 && THEME_PRELUDE.test(prelude)) continue;
        if (
          around.length === 1 &&
          DARK_SCHEME_PRELUDE.test(around[0] ?? "") &&
          prelude === ":root"
        ) {
          continue;
        }
        const inner = topLevelBlocks(block.body);
        if (prelude.startsWith("@") && inner.length > 0) {
          scan(inner, [...around, prelude]);
          continue;
        }
        for (const [found] of block.body.matchAll(stock))
          problems.push(`${name}: ${found.slice(0, -1).trim()})`);
      }
    };
    scan(TOP_LEVEL_BLOCKS, []);
    expect(problems).toEqual([]);
  });

  test("each styles.css colour rule reads its token by selector and property", () => {
    expect(RULE_READINGS).toHaveLength(45);
    const rules = TOP_LEVEL_BLOCKS.filter(({ prelude }) => !prelude.startsWith("@"));
    const problems: string[] = [];
    for (const [selector, property, value] of RULE_READINGS) {
      const found = rules
        .filter((rule) => collapsed(rule.prelude) === selector)
        .flatMap((rule) => ruleDeclarations(rule.body))
        .filter((declaration) => declaration.property === property)
        .map((declaration) => collapsed(declaration.value));
      if (found.length !== 1 || found[0] !== value) {
        problems.push(
          `${selector} { ${property} }: ${found.length === 0 ? "missing" : found.join(", ")}, the table has ${value}`
        );
      }
    }
    expect(problems).toEqual([]);
  });

  test("no styles.css dark-scheme block holds a rule other than :root token declarations", () => {
    const problems: string[] = [];
    for (const media of TOP_LEVEL_BLOCKS) {
      const prelude = collapsed(media.prelude);
      if (!DARK_SCHEME_PRELUDE.test(prelude)) continue;
      for (const rule of topLevelBlocks(media.body)) {
        const selector = collapsed(rule.prelude);
        if (selector !== ":root") {
          problems.push(`${prelude} { ${selector} }: a rule of its own, not a token declaration`);
          continue;
        }
        for (const { property } of ruleDeclarations(rule.body)) {
          if (!property.startsWith("--color-") && property !== "--shadow-popup") {
            problems.push(`${prelude} { :root }: declares ${property}, not a --color-* token`);
          }
        }
      }
    }
    expect(problems).toEqual([]);
  });
});
