import type { IssueStatus } from "@legion/contracts/dispatch-tools-constants";
import {
  BADGE_BLOCKING_TEXT,
  BADGE_HIGH_TEXT,
  BADGE_PRIMARY_TEXT,
  badgeHigh,
  badgeLow,
  CANVAS,
  type ColorPair,
  calloutInfoBg,
  DANGER_TEXT,
  pair,
  registerText,
  SUCCESS_TEXT,
  SURFACE,
  SURFACE_MUTED_STRONG,
  surfaceRecessedBg,
  TEXT_PRIMARY,
  TEXT_SECONDARY,
  THEME_COLORS,
} from "@legion/design/theme/classes";
import * as P from "@legion/design/theme/palette";
import {
  badgeBlocking,
  calloutDangerBg,
  calloutWarningBg,
  focusVisibleRing,
} from "@legion/design/theme/shell-classes";
import * as PFeature from "./palette";
import { pageInkText } from "./shell-classes";
/** Dispatch-only class-role tokens from `styles.css`, paired with their light and dark
 *  swatches. The shared roles live in `@legion/design/theme/classes`'s `THEME_COLORS`. */
export const FEATURE_COLORS = {
  "switch-on": pair(P.SKY_600, P.SKY_500),
  "badge-info-hover": pair(P.SKY_200, P.SKY_900),
  "badge-info-outline": pair(P.SKY_300, P.SKY_800),
  "badge-info-edge": pair(P.SKY_200, P.SKY_800),
  "badge-danger-hover": pair(P.ROSE_200, P.ROSE_900),
  "diff-removed-ink": pair(P.ROSE_950, P.ROSE_100),
  "search-hit-ink": pair(P.AMBER_950, P.AMBER_100),
  "success-strong": pair(P.EMERALD_600, P.EMERALD_400),
  "diff-added": pair(P.EMERALD_100, P.EMERALD_900),
  "diff-added-ink": pair(P.EMERALD_950, P.EMERALD_100),
  "status-connected": pair(P.EMERALD_100, P.EMERALD_950),
  "chart-empty": pair(P.SLATE_300, P.SLATE_600),
  "chart-target": pair(P.SLATE_500, P.SLATE_300),
  "reference-line": pair(P.SKY_300),
  "rail-needs-you": pair(P.AMBER_500),
  "selection-bar": pair(P.NEUTRAL_900),
  "selection-bar-ink": pair(P.NEUTRAL_100),
  "selection-bar-key-ink": pair(P.NEUTRAL_300),
  "status-triage": pair(P.SKY_100),
  "status-icebox": pair(P.SKY_200),
  "status-backlog": pair(P.SKY_300),
  "status-todo": pair(P.SKY_400),
  "status-in-progress": pair(P.SKY_500),
  "status-testing": pair(P.SKY_700),
  "status-needs-review": pair(P.SKY_800),
  "status-retro": pair(P.SKY_900),
  "status-done": pair(P.SKY_950),
  "status-ink": pair(P.SKY_950),
} as const satisfies Readonly<Record<string, ColorPair>>;

/** Dispatch-only tint tokens from `styles.css` that a class utility names directly (translucent,
 *  no OKLCH swatch). The shared tints are `@legion/design/theme/classes`'s `THEME_TINTS`. The
 *  text-on-background check reads every `*_TINTS` export of an app's class modules, as it reads
 *  `*_COLORS`. */
export const FEATURE_TINTS = ["details-scrim", "selection-bar-tint"] as const;

/** `focusVisibleRing` drawn on a mark inside its control (a `group`): the rewrite badge's pill,
 *  whose button is a larger tap target around it. */
export const groupFocusVisibleRing = "group-focus-visible:ring-2 group-focus-visible:ring-focus";

/**
 * A single light-to-dark lifecycle scale, independent of the page's background: one row per
 * issue status, holding the rendered class string of its tokens and, beside it, the
 * `THEME_COLORS` pairs of those two tokens, which the contrast check registers. The class
 * string stays a static literal (Tailwind's scanner reads this file as text), so the row is what
 * ties `bg-status-testing text-on-accent` to `FEATURE_COLORS["status-testing"]` and
 * `THEME_COLORS["on-accent"]`: a shade changes in `THEME_COLORS` and `styles.css`, not here, and
 * a status with no row of its own is a type error rather than an unstyled chip.
 */
const ISSUE_STATUS_SCALE: Record<IssueStatus, readonly [string, ColorPair, ColorPair]> = {
  triage: [
    "bg-status-triage text-status-ink",
    FEATURE_COLORS["status-triage"],
    FEATURE_COLORS["status-ink"],
  ],
  icebox: [
    "bg-status-icebox text-status-ink",
    FEATURE_COLORS["status-icebox"],
    FEATURE_COLORS["status-ink"],
  ],
  backlog: [
    "bg-status-backlog text-status-ink",
    FEATURE_COLORS["status-backlog"],
    FEATURE_COLORS["status-ink"],
  ],
  todo: [
    "bg-status-todo text-status-ink",
    FEATURE_COLORS["status-todo"],
    FEATURE_COLORS["status-ink"],
  ],
  in_progress: [
    "bg-status-in-progress text-status-ink",
    FEATURE_COLORS["status-in-progress"],
    FEATURE_COLORS["status-ink"],
  ],
  testing: [
    "bg-status-testing text-on-accent",
    FEATURE_COLORS["status-testing"],
    THEME_COLORS["on-accent"],
  ],
  needs_review: [
    "bg-status-needs-review text-on-accent",
    FEATURE_COLORS["status-needs-review"],
    THEME_COLORS["on-accent"],
  ],
  retro: [
    "bg-status-retro text-on-accent",
    FEATURE_COLORS["status-retro"],
    THEME_COLORS["on-accent"],
  ],
  done: ["bg-status-done text-on-accent", FEATURE_COLORS["status-done"], THEME_COLORS["on-accent"]],
};
/** The class string of each row, which is all a chip needs. Written out rather than derived,
 *  because `Object.fromEntries` answers a string-keyed map and recovering the nine keys from
 *  it takes an assertion — the thing this scale is typed to avoid. */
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

/** An ask's question as the card draws it: its first paragraph, which is the decision, in the
 *  card's question type, and every paragraph after it - the facts and the recommendation a
 *  question that stands alone carries - a step down, in body type and `TEXT_SECONDARY`, so the
 *  decision reads first. */
export const askQuestionProse =
  "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-ink-secondary";

/** A component's fill bar (`done/total`): the gray track is `SURFACE_MUTED_STRONG` on the row's
 * `SURFACE` card; the fill inside it is `SUCCESS_TEXT`'s shades, a UI boundary against the track
 * (3:1, like the focus ring). */
export const PROGRESS_TRACK = SURFACE_MUTED_STRONG;
export const PROGRESS_FILL = SUCCESS_TEXT;
/** A component whose work is all done — and whose non-external descendants all have work —
 * renders the whole bar `progressFillDone`, a boundary against the card itself. */
export const PROGRESS_FILL_DONE = FEATURE_COLORS["success-strong"];
export const progressTrack = "bg-surface-muted-strong";
export const progressFill = "bg-success";
export const progressFillDone = "bg-success-strong";
/** The hatched (dashed) outline every row wears while the model is not to be trusted — the last
 * import failed or the source has not been checked for two ticker intervals — paired with
 * `border-dashed`; a boundary against the row's card. */
export const TRUST_WARNING_BORDER = THEME_COLORS["warning-line"];
export const trustWarningBorder = "border-warning-line";

registerText("progress fill on its track", PROGRESS_FILL, PROGRESS_TRACK, 3);
registerText("finished progress bar on surface", PROGRESS_FILL_DONE, SURFACE, 3);
registerText("trust warning outline on surface", TRUST_WARNING_BORDER, SURFACE, 3);
registerText("trust warning outline on canvas", TRUST_WARNING_BORDER, CANVAS, 3);
/** A decision its maker was unsure of: amber text and an amber rule on the leading edge, on the
 * Decisions tab's `Unsure:` paragraph and on the margin card beside a spec block it shaped, so a
 * reader sees which of the agent's choices it was not sure of. The text is a 4.5:1 pair on the
 * panel's surface and the rule a 3:1 boundary against it. */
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
export const suggestionAddedBg = "bg-callout-success";
export const suggestionAddedText = "text-callout-success-body";
export const suggestionRemovedBg = "bg-callout-danger";
export const suggestionRemovedText = "text-badge-danger-ink";
export const DIFF_ADDED_BG = FEATURE_COLORS["diff-added"];
export const DIFF_ADDED_TEXT = FEATURE_COLORS["diff-added-ink"];
export const DIFF_REMOVED_BG = THEME_COLORS["badge-danger-raised"];
export const DIFF_REMOVED_TEXT = FEATURE_COLORS["diff-removed-ink"];
export const diffAddedBg = "bg-diff-added";
export const diffAddedText = "text-diff-added-ink";
export const diffRemovedBg = "bg-badge-danger-raised";
export const diffRemovedText = "text-diff-removed-ink";

registerText("suggestion-added text", SUGGESTION_ADDED_TEXT, SUGGESTION_ADDED_BG);
registerText("suggestion-removed text", SUGGESTION_REMOVED_TEXT, SUGGESTION_REMOVED_BG);
registerText("diff-added text", DIFF_ADDED_TEXT, DIFF_ADDED_BG);
registerText("diff-removed text", DIFF_REMOVED_TEXT, DIFF_REMOVED_BG);
export const SEARCH_HIT_BG = THEME_COLORS["badge-warning"];
export const SEARCH_HIT_TEXT = FEATURE_COLORS["search-hit-ink"];
export const searchHitBg = "bg-badge-warning";
export const searchHitText = "text-search-hit-ink";

registerText("search hit text", SEARCH_HIT_TEXT, SEARCH_HIT_BG);
/** The ask card's rewrite badge is a control (it shows the original wording, or tries a failed
 *  rewrite again), so each tone it wears darkens one step under the pointer. Decorative fills
 *  behind the badge's own registered text pairs; the hover shades keep the same text. */
export const badgePrimaryHoverBg = "hover:bg-badge-info-hover";
export const badgeBlockingHoverBg = "hover:bg-badge-danger-hover";
registerText(
  "primary badge text on its hover",
  BADGE_PRIMARY_TEXT,
  FEATURE_COLORS["badge-info-hover"]
);
registerText(
  "blocking badge text on its hover",
  BADGE_BLOCKING_TEXT,
  FEATURE_COLORS["badge-danger-hover"]
);

/** Priority is the only badge that uses a geometric tag rather than a pill. P2 and P3 stay
 * neutral so only genuinely urgent work competes with an ask's urgency accent. */
export const priorityBadge = [badgeBlocking, badgeHigh, badgeLow, badgeLow] as const;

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

export const STATUS_CONNECTED_BG = FEATURE_COLORS["status-connected"];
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

/** The Inbox's count on the navigation rail (`railNeedsYouBadgeBg` and `railNeedsYouBadgeText` of
 *  `shell-classes.ts`), which stays dark in both schemes as the rest of the rail does. */
registerText("rail needs-you badge text", THEME_COLORS.rail, FEATURE_COLORS["rail-needs-you"]);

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
/** A decision (`:::ask`) block rendered inside a document: the inbox card's left accent above,
 * plus a faint tint of the same hue on the card body so the block reads as a decision before its
 * pill is read. The three urgent tints are the danger/warning/info callout backgrounds; low
 * urgency has no hue of its own and sits on the recessed surface. Its muted text uses the
 * stronger `TEXT_MUTED_ON_SURFACE_MUTED` shade because plain `TEXT_MUTED` measures under AA on
 * the amber tint; its malformed notice is `dangerText`. */
export const askBlockTint = {
  blocking: calloutDangerBg,
  high: calloutWarningBg,
  low: surfaceRecessedBg,
  med: calloutInfoBg,
} as const;

/** The Inbox row's unread mark: a small filled dot beside a thread whose newest write the
 *  reader has not read. Like `liveDotBg` it carries no label text of its own, so it takes a
 *  saturated fill to stay legible at that size, and the row's own bold title says the same
 *  thing without colour. Decorative - the dot is labelled `Unread` - so no contrast check
 *  applies. */
export const unreadDotBg = "bg-accent";

/** `secondaryButtonHoverBorder` and `secondaryButtonDisabledText` for a box a button draws inside
 *  itself, as the priorities' trigger draws its "+" square inside its hit area: keyed to the
 *  button, which carries `group`, since `refused:` tests the element it is on and the box is
 *  never `disabled` or refused itself. */
export const secondaryButtonGroupHoverBorder = "group-not-refused:group-hover:border-accent";
export const secondaryButtonGroupDisabledText = "group-refused:text-ink-disabled";

/** The rewrite badge while it shows the original wording: the Rewritten badge's own blue as an
 *  outline, so it reads as the same control pressed rather than as a busy state. */
export const badgePrimaryOutline =
  "border border-badge-info-outline text-badge-info-ink hover:bg-callout-info";
registerText("primary outline badge text on surface", BADGE_PRIMARY_TEXT, SURFACE);
/** The Rewritten badge's own edge: a 1 px rule a step darker than its fill, so the badge keeps
 *  its shape on a tinted surface (a selected comment, a decision block) where the fill alone is
 *  almost the tint. Decorative; the badge's text pair is registered above. */
export const badgePrimaryEdge = "border-badge-info-edge";

/** The bar over words a reader selected in an ask, a comment or a message
 *  (`features/threads/SelectedWordsBar.tsx`): the document editor's own selection bar
 *  (`.dispatch-action-bar`, `@legion/proof-editor`'s `lib.css`, `#1f1f1f` under `#f5f5f5`) drawn
 *  again in the palette's nearest shades, the same neutral charcoal pill in either scheme, with
 *  each action's key in a faint chip beside its name, as the card's menu draws its keys. The
 *  chip's fill is a white tint over the pill, so its text is measured against the pill. */
export const selectionBarBg = "border-selection-bar-tint bg-selection-bar";
/** The bar's lift: `--color-contents-shadow`, black at 20%, the editor bar's own shadow. */
export const selectionBarShadow = "shadow-[0_6px_18px_var(--color-contents-shadow)]";
export const selectionBarText = "text-selection-bar-ink";
export const selectionBarKey = "bg-selection-bar-tint text-selection-bar-key-ink";
export const selectionBarButtonHoverBg = "hover:bg-selection-bar-tint";
registerText(
  "selection bar action",
  FEATURE_COLORS["selection-bar-ink"],
  FEATURE_COLORS["selection-bar"]
);
registerText(
  "selection bar key",
  FEATURE_COLORS["selection-bar-key-ink"],
  FEATURE_COLORS["selection-bar"]
);

// ---------------------------------------------------------------------------------------------
// The issue page's palette (dispatch://INFRA-1196): the approved prototype's colours, as
// `styles.css` declares them in `@theme` under names that say what each is on that page. A
// token's utility (`text-page-ink`) carries both schemes itself, because `styles.css` swaps the
// value behind the name in the dark scheme, so a composite here writes no scheme variant for it.
// `PAGE_COLORS` says which swatch each name renders in each scheme: the contrast checks below are
// registered against it, and `text-on-background.test.ts` reads a composite's token through it.
// ---------------------------------------------------------------------------------------------

export const PAGE_COLORS = {
  "icon-rail": pair(PFeature.ICON_RAIL),
  "icon-rail-accent": pair(PFeature.ICON_RAIL_ACCENT),
  "icon-rail-active": pair(PFeature.ICON_RAIL_ACTIVE),
  "icon-rail-text": pair(PFeature.ICON_RAIL_TEXT),
  "page-bullet": pair(PFeature.PAGE_BULLET, P.SLATE_500),
  "page-agent": pair(PFeature.PAGE_AGENT, P.SLATE_400),
  "page-check": pair(PFeature.PAGE_CHECK, P.INDIGO_400),
  "page-check-tint": pair(PFeature.PAGE_CHECK_TINT, P.INDIGO_950),
  "page-child": pair(PFeature.PAGE_CHILD, P.PINK_400),
  "page-child-text": pair(P.PINK_700, P.PINK_400),
  "page-child-tint": pair(PFeature.PAGE_CHILD_TINT, P.PINK_950),
  "page-decision": pair(PFeature.PAGE_DECISION, P.VIOLET_400),
  "page-decision-tint": pair(PFeature.PAGE_DECISION_TINT, P.VIOLET_950),
  "page-failed": pair(PFeature.PAGE_FAILED, P.RED_400),
  "page-guide": pair(PFeature.PAGE_GUIDE, P.SLATE_800),
  "page-hair": pair(PFeature.PAGE_HAIR, P.SLATE_700),
  "page-in-progress": pair(PFeature.PAGE_IN_PROGRESS, P.BLUE_400),
  "page-ink": pair(PFeature.PAGE_INK, P.SLATE_100),
  "page-issue": pair(PFeature.PAGE_ISSUE, P.STONE_300),
  "page-lens": pair(PFeature.PAGE_LENS, P.FUCHSIA_400),
  "page-lens-tint": pair(PFeature.PAGE_LENS_TINT, P.FUCHSIA_950),
  "page-line": pair(PFeature.PAGE_LINE, P.SLATE_800),
  "page-mark": pair(PFeature.PAGE_MARK, P.SLATE_800),
  "page-muted": pair(PFeature.PAGE_MUTED, P.SLATE_300),
  "page-not-run": pair(PFeature.PAGE_NOT_RUN, P.GRAY_400),
  "page-pane": pair(PFeature.PAGE_PANE, P.SLATE_900),
  "page-paper": pair(PFeature.PAGE_PAPER, P.SLATE_950),
  "page-passed": pair(PFeature.PAGE_PASSED, P.GREEN_400),
  "page-person": pair(PFeature.PAGE_INK, P.SLATE_100),
  "page-person-tint": pair(PFeature.PAGE_PERSON_TINT, P.STONE_800),
  "page-question": pair(PFeature.PAGE_QUESTION, P.BLUE_400),
  "page-question-tint": pair(PFeature.PAGE_QUESTION_TINT, P.BLUE_950),
  "page-quiet": pair(PFeature.PAGE_QUIET, P.SLATE_400),
  "page-statement": pair(PFeature.PAGE_STATEMENT, P.TEAL_400),
  "page-statement-tint": pair(PFeature.PAGE_STATEMENT_TINT, P.TEAL_950),
  "page-step": pair(PFeature.PAGE_STEP, P.AMBER_400),
  "page-step-tint": pair(PFeature.PAGE_STEP_TINT, P.AMBER_950),
  "page-waiting": pair(PFeature.PAGE_WAITING, P.ORANGE_400),
  "page-waiting-text": pair(PFeature.PAGE_WAITING_TEXT, P.ORANGE_300),
  "page-waiting-tint": pair(PFeature.PAGE_WAITING_TINT, P.ORANGE_950),
  "page-words": pair(PFeature.PAGE_WORDS, P.SLATE_200),
} as const satisfies Readonly<Record<string, ColorPair>>;

/** The colour pair a page token renders, by its name in `PAGE_COLORS`. */
function pageColor(name: keyof typeof PAGE_COLORS): ColorPair {
  return PAGE_COLORS[name];
}

/** The page itself: its white paper and its hairline rule. Its ink, the two greys under it and
 *  its line rule are in `shell-classes.ts` (`pageInkText`, `pageMutedText`, `pageQuietText`,
 *  `pageLineBorder`). */
export const pagePaperBg = "bg-page-paper";
export const pageHairBorder = "border-page-hair";
/** The Contents pane at the page's left, its marked row, and the guide a nested row hangs from. */
export const pagePaneBg = "bg-page-pane";
export const pageMarkBg = "bg-page-mark";
export const pageGuideBg = "bg-page-guide";
/** The ink as a fill: a switch's track while it is on, and the rule that marks the current row;
 *  the hairline grey as the track while it is off. A switch's own words say its state
 *  (`aria-pressed`), so its track is decoration. */
export const pageInkBg = "bg-page-ink";
export const pageInkBorder = "border-page-ink";
export const pageHairBg = "bg-page-hair";
/** The bullet of a node by its kind: an ask, a person's words, the issue itself; and the dot of
 *  something that waits on the reader. A bullet sits beside its words, which say the kind. */
export const pageQuestionBg = "bg-page-question";
export const pagePersonBg = "bg-page-person";
export const pageIssueBg = "bg-page-issue";
export const pageWaitingBg = "bg-page-waiting";

/** The header's small bordered control (the prototype's `.hbtn`): Details, the overflow menu and
 *  the phone's `☰`. From `md` up its 20 px line, `md:py-px` and its border make it 24 px tall,
 *  and below `md`, `min-h-6` lifts it to 24 px. Below 1280 px, where a pointer of the device
 *  is coarse, the 44 px floor in `styles.css` outranks those classes until the header's own rule
 *  lowers that floor. 24 px is the least
 *  a touch target may be (WCAG 2.5.8), and ruling 3 gives the header's controls that size at
 *  390 px because the header there is held to eight lines and 250 px, nine and 280 px while an
 *  approval request waits on the reader, which leaves no room for more (dispatch://INFRA-1196
 *  R13, rulings 3 and 8 of its build-rulings-md). */
export const pageHeaderControl = `inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center gap-1.5 rounded-[7px] border px-2.5 text-xs leading-5 font-medium md:min-h-0 md:min-w-0 md:py-px border-page-line bg-page-paper text-page-muted ${focusVisibleRing}`;
/** The filter row's box for words, opened from its control (`IssuePresets.tsx`): the page's
 *  hairline rule, its paper and its ink, the rule in the ink while it holds the caret. */
export const pageField =
  "border-page-hair bg-page-paper text-page-ink placeholder:text-page-quiet focus:border-page-ink";
/** An issue's status as the header's pill draws it (the prototype's `.st-*`): in progress, under
 *  test and in review in the in-progress blue, done in the passed green, and every other status
 *  in the not-run grey. The pill's glyph and its word say the status; the colour repeats it. */
export const pageStatusProgressText = "text-page-in-progress";
export const pageStatusDoneText = "text-page-passed";
export const pageStatusIdleText = "text-page-not-run";
/** The count of what waits on the reader (the prototype's `.waitchip`): its words on the waiting
 *  tint, inside a rule and beside a dot of the waiting colour. */
export const pageWaitingChip = "border-page-waiting bg-page-waiting-tint text-page-waiting-text";
/** A label as the header and Details draw it (the prototype's `.lchip`). */
export const pageLabelChip = "border-page-hair bg-page-pane text-page-muted";
/** A person's initial in a filled circle (the prototype's `.ava`). */
export const pageAvatar = "bg-page-ink text-page-paper";
export const pageSegmentProgressBg = "bg-page-in-progress";
export const pageSegmentBg = "bg-page-hair";
/** A row of Details (the prototype's `.frow`): its rule, and the hover of a row that is a
 *  control of its own (a file, a menu item). */
export const pageRowBorder = "border-page-line";
export const pageRowHoverBg = "hover:bg-page-mark";
/** What the header says of a write Dispatch refused, in the failed red on the page's paper; and
 *  the filter row's word for the checks that failed (the prototype's `.sig.bad`). */
export const pageFailedText = "text-page-failed";
/** The filter row's word for the decisions waiting for the reader's review (the prototype's
 *  `.sig.dec`), in the decisions' violet. */
export const pageDecisionText = "text-page-decision";

/** A node's row of the outline (the prototype's `.card`): its words, one step off the ink; the
 *  reader's own words in the ink itself (`.k-his .body`); the grey of what stands beside them
 *  in the margin; the faint guide each level hangs from (`.tn > .kids`); and the focused row,
 *  on the pane's grey inside a hairline, with the muted rule at its leading edge
 *  (`.card.focused`). The prototype's `#F5F5F4` is the pane's `#FAFAF9` here, because its
 *  quiet grey margin reads 4.40:1 on the darker one and 4.59:1 on this, AA's 4.5:1 for 12 px. */
export const pageWordsText = "text-page-words";
export const pageGuideLineBg = "bg-page-line";
export const pageFocusedRow =
  "bg-page-pane shadow-[0_0_0_1px_var(--color-page-hair),inset_3px_0_0_var(--color-page-muted)]";
/** The ink rule at the leading edge of the reader's own words (`.k-his .nc`), which is their
 *  second left edge: 2 px of ink and 10 px of padding (R34). */
export const pageOwnWordsRule = "shadow-[inset_2px_0_0_var(--color-page-ink)] pl-2.5";
/** A folded branch's bullet keeps a halo of the hairline grey around it (`.card.collapsed`). */
export const pageFoldedHalo = "shadow-[0_0_0_4px_var(--color-page-hair)]";
/** The conversation's current point, the node the reader's next turn answers: a quiet ring 2 px
 *  off the bullet's dot on the point's own row. It is an outline and not a shadow because a
 *  folded branch's halo is a box-shadow, and the ring has to stand outside it without the two
 *  classes fighting over one property; an outline is also still drawn in forced colours, where a
 *  shadow is not. The colour is part B's `--color-page-quiet` (styles.css), which Tailwind serves
 *  as `outline-page-quiet`. */
export const pagePointRing = "outline-[1.5px] outline-offset-2 outline-page-quiet";
/** The same ring on a folded branch's bullet (R12), 5 px off the dot so it stands outside the
 *  4 px halo (`pageFoldedHalo`). */
export const pagePointRingFolded = "outline-[1.5px] outline-offset-[5px] outline-page-quiet";
/** A lighter ring on the bullet of each row above the current point on its path while the
 *  point's own row is folded away (R12), so the reader sees which branch to open: thinner, and
 *  in part B's `--color-page-bullet`, served as `outline-page-bullet`. An outline for the same
 *  reasons as `pagePointRing`. */
export const pagePathRing = "outline-1 outline-offset-2 outline-page-bullet";
/** The path's ring on a folded branch's bullet (R12), outside its 4 px halo. */
export const pagePathRingFolded = "outline-1 outline-offset-[5px] outline-page-bullet";
/** Each kind of node's colour (the prototype's `--k`): its bullet's fill, and the words of the
 *  tag that names a typed kind at the right of its row (R34). An agent's words have the quiet
 *  grey bullet and no tag; a person's the ink. The tag's word says the kind, and the author's
 *  name and shape say whose words a turn is, so the colour repeats what is written (R6). A
 *  child issue's tag is drawn in a deeper shade of its pink than its bullet, `pink-700`: the
 *  prototype's `#DB2777` reads 4.40:1 on the focused row's ground and 3.93:1 on the Contents
 *  pane's marked row, under the 4.5:1 WCAG 1.4.3 asks of text wherever it is drawn. */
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
/** A node's state and a check's result, each in its own colour. In the margin's second line
 *  (`.ms`), what waits on the reader is in the waiting orange, a decision waiting for review in
 *  the decisions' violet, and every other state quiet. In a check's result (`.res`), one that
 *  passed is in the passed green, one that failed in the failed red, and one not run or out of
 *  date in the not-run grey (`.res.not_run, .res.stale`). Each is a word and a shape as well
 *  (R6, R17). */
export const pageStateText = {
  decision: "text-page-decision",
  failed: "text-page-failed",
  notRun: "text-page-not-run",
  passed: "text-page-passed",
  quiet: "text-page-quiet",
  waiting: "text-page-waiting-text",
} as const;

/**
 * The issue page's one place to write, at the foot of its outline (the prototype's `#composer`
 * and `.cbox`): a box on the paper inside the hairline, its ink rule while the caret is in it,
 * and while it answers a question the waiting colour around it and on the line naming the
 * question (`.cbox.answering`, `.tgt.ans`). Its foot fades the outline into the paper above it.
 * The line is one row of text that grows to 150 px; the kinds it writes are chips in their
 * kind's colour, filled while pressed (`.ck`), and on a phone they are drawn only while the
 * caret is in the box. Every word in it says what it is, so the colours repeat what is written
 * (R6). A phone here is a window 760 px wide or narrower, the prototype's breakpoint; Tailwind
 * builds `max-[761px]:` as a width under 761 px, so it holds 760 px, as the issue page's design
 * decided.
 */
export const pageComposer = {
  answering:
    "border-page-waiting shadow-[0_0_0_1px_var(--color-page-waiting),0_2px_12px_var(--color-composer-shadow)] focus-within:border-page-waiting",
  box: "group flex min-w-0 flex-col gap-[3px] rounded-[10px] border border-page-hair bg-page-paper py-[5px] pr-1.5 pl-3 shadow-[0_2px_12px_var(--color-composer-shadow)] focus-within:border-page-ink",
  // The kinds' chips, which `packages/design/src/components/Chip.tsx` draws as its composer kind
  // shape (`ChipPageShape`): the shape here, and the kind's colours at rest and while pressed.
  chip: "inline-flex items-center gap-1 rounded-full border px-2 text-xs leading-5 font-semibold max-[761px]:hidden max-[761px]:group-focus-within:inline-flex",
  chipOff: {
    ask: "border-page-question bg-page-paper text-page-question",
    comment: "border-page-ink bg-page-paper text-page-ink",
  },
  chipOn: {
    ask: "border-page-question bg-page-question text-page-paper",
    comment: "border-page-ink bg-page-ink text-page-paper",
  },
  controls: "flex flex-none flex-wrap items-center gap-[5px] pb-px",
  // The placeholder is one line, cut by its box: the field grows with what is typed and reads
  // its own scroll height for that (`MentionComposer`'s autosize), which a wrapped placeholder
  // would count, so the empty box at rest would be as tall as its hint (162 px at 390 px).
  // On a phone the field takes the line's whole width once the box holds the caret, and the
  // kinds and Send stand under it (the prototype's `.cbox:focus-within .crow1`).
  field:
    "block max-h-[150px] min-h-[26px] min-w-0 flex-1 resize-none border-0 bg-transparent py-px text-[15px] leading-6 text-page-ink outline-none placeholder:truncate placeholder:text-page-quiet max-[761px]:group-focus-within:basis-full",
  foot: "bg-[linear-gradient(transparent,var(--color-page-paper)_8px)] pt-2 pb-2 max-[761px]:pt-2.5",
  line: "flex min-w-0 items-end gap-2 max-[761px]:group-focus-within:flex-wrap",
  option:
    "inline-flex items-center gap-1 rounded-full border border-page-waiting px-2 text-xs leading-5 font-semibold text-page-waiting-text aria-pressed:bg-page-waiting-tint aria-pressed:text-page-ink",
  target:
    "flex min-w-0 max-w-full items-center gap-1.5 self-start rounded-md bg-page-pane pl-2 text-xs leading-[22px] text-page-muted",
  targetAnswering: "bg-page-waiting-tint text-page-waiting-text",
  targetClear: "flex-none px-1.5 text-sm leading-5 text-page-quiet",
} as const;
/** Send as the composer draws it (`#csend`): the ink, the waiting colour's text shade while it
 *  sends an answer, and hairline grey while `RefusableButton` refuses a press. */
const pageSendBox = `ml-1 rounded-[7px] px-3 py-px text-xs leading-[22px] font-semibold text-page-paper refused:cursor-default refused:bg-page-hair refused:text-page-muted ${focusVisibleRing}`;
export const pageSend = `${pageSendBox} bg-page-ink`;
export const pageSendAnswer = `${pageSendBox} bg-page-waiting-text`;

/** A control of the issue page's box - a kind's chip, the control that ends its target, a
 *  refusal's Retry and Discard draft - with its words centred in its target. The target's 24 by
 *  24 px at every width (WCAG 2.2's 2.5.8, which `pageComposer`'s 22 px chips and 20 px clear
 *  control fall short of) is one rule of `styles.css`, which holds every button of the box to it,
 *  Send and Stop trying too. Below 1280 px, where a pointer of the device is coarse, this rule
 *  replaces the 44 px floor. */
export const pageComposerControl = "inline-flex items-center justify-center";

/** The quiet line of what the focused row's reader can do with it, under its words (the
 *  prototype's `.acts`): plain words in the muted grey, each a control that underlines on hover,
 *  and an open question's options as the choices of its answer, the picked one on the waiting
 *  tint (`button.opt`). An option's words are in the waiting colour only while the question
 *  waits on the reader, which the row adds (`NodeRow.tsx`'s `NodeOptions`); every other open
 *  question's are the quiet grey. */
export const pageRowActs =
  "flex min-w-0 flex-wrap items-center gap-x-4 text-xs leading-6 font-medium text-page-muted";
export const pageRowAct = "hover:text-page-ink hover:underline";
export const pageRowOption =
  "-ml-1.5 flex w-[calc(100%+6px)] items-baseline gap-2 rounded-[5px] px-1.5 text-left hover:bg-page-waiting-tint aria-pressed:bg-page-waiting-tint aria-pressed:font-semibold aria-pressed:text-page-ink";

/** The shape of the issue page's Add menu (`IssueAddMenu.tsx`), the prototype's `#menu`. The
 *  caller says which edge it hangs from (`left-0` or `right-0`). */
export const pageMenu = `absolute top-full z-30 mt-1 flex min-w-[260px] flex-col rounded-[10px] border p-1.5 shadow-[0_12px_30px_var(--color-menu-shadow)] ${pageHairBorder} ${pagePaperBg}`;
/** One item of that menu, the prototype's `.mi`: 14 px in the ink, the mark grey under the
 *  pointer. */
export const pageMenuItem = `min-h-11 rounded-[7px] px-2 py-[7px] text-left text-sm font-medium md:min-h-0 ${pageInkText} ${pageRowHoverBg}`;

for (const ground of ["page-paper", "page-pane"] as const) {
  for (const ink of ["page-ink", "page-words", "page-muted", "page-quiet"] as const) {
    registerText(`${ink} text on ${ground}`, pageColor(ink), pageColor(ground));
  }
}
registerText("page-paper text on page-ink", pageColor("page-paper"), pageColor("page-ink"));
registerText("page-ink text on page-mark", pageColor("page-ink"), pageColor("page-mark"));
// A check's command in a node's body: the muted grey on the mark grey (`NodeFacts.tsx`).
registerText("page-muted text on page-mark", pageColor("page-muted"), pageColor("page-mark"));
// A row's twisty is a control's shape on the marked row's ground (WCAG 1.4.11).
registerText("page-quiet twisty on page-mark", pageColor("page-quiet"), pageColor("page-mark"), 3);
// Each kind's colour as the words of its tag on the paper, and on the tint drawn behind it.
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
// The waiting colour's words on the paper: a state that waits on the reader in the margin
// (`pageStateText.waiting`) and a waiting question's options in the composer
// (`pageComposer.option`). The quiet grey on the waiting tint: the control that clears the
// composer's target while it answers a question (`pageComposer.targetClear` inside
// `targetAnswering`), and under the pointer an option of an open question that does not wait on
// the reader (`pageRowOption`'s hover).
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
// The words a row draws in its kind's colour - its tag, its state, a waiting question's
// options - on the focused row's ground, and the marks of a Contents entry on the pane and on
// its marked row: text, so 4.5:1 wherever it is drawn, the focused row included (WCAG 1.4.3).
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
// A bullet and a waiting dot are shapes beside the words that name them (WCAG 1.4.11).
//
// The agent's bullet, `page-bullet` (the prototype's `#A8A29E`), is not registered: it reads
// 2.52:1 on the paper, under 1.4.11's 3:1, and is kept because it is never what says a thing.
// Whose words a turn is is said by the author's name and its shape in the row's margin, and an
// untyped turn's bullet says nothing else (R9, R34); whether a branch is folded is said by its
// fold control's name, `aria-expanded`, and the count of what it holds beside its one line
// (R1). The same holds for a context row's `page-hair` bullet, whose row is marked by its quiet
// words. A kind whose bullet were the only thing telling it apart would have to be registered
// here and pass.
for (const ground of ["page-paper", "page-pane"] as const) {
  for (const bullet of ["page-question", "page-person", "page-issue", "page-waiting"] as const) {
    registerText(`${bullet} bullet on ${ground}`, pageColor(bullet), pageColor(ground), 3);
  }
}

// The page colour pairs of the `ON_PAGE` tables of `packages/design/src/components/MultiSelect.tsx`, `ApprovalChip.tsx` and
// `AskCard.tsx` that no registration above holds, so `palette.test.ts` measures each
// (`shared-controls.tooltips.test.tsx` holds every pair of those tables registered): a picker
// option's detail, muted words on the mark grey of its active row and of the row under the
// pointer; and a refused filled action's words, Approve's or Answer's, muted on the hairline
// grey it turns.
registerText("page-muted text on page-mark", pageColor("page-muted"), pageColor("page-mark"));
registerText("page-muted text on page-hair", pageColor("page-muted"), pageColor("page-hair"));

/** The icon rail the issue page draws in place of the navigation column (R14): the prototype's
 *  `#rail`, dark in both schemes, its current entry white on a lighter ground with an accent
 *  rule at its leading edge. */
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
/** The darker backdrop a picture opened at full size sits on (`picture-lightbox.ts`). */
export const backdrop80 = "bg-backdrop/80";
/** The Details drawer's scrim uses the prototype's translucent ink in both schemes. */
export const detailsBackdrop25 = "bg-details-scrim";

/** A composer reference chip's border: fixed both schemes (its `sky-800`/`sky-300` text is
 * `badgeMed.text`'s own values, reused directly; its hover border is `controlHoverBorder`). */
export const referencePillBorder = "border-reference-line";

/** The "new since you last read" divider's rule lines: purely decorative (a 1px-tall bar), no
 * contrast check applies. */
export const newDividerLine = "bg-callout-info-line";

/** An issue's progress bar: a 6px-tall decorative fill on `surfaceMutedStrongBg`'s track, so no
 * contrast check applies; the link accent, so it reads as the page's one accent colour. */
export const progressBarFill = "bg-focus";

/** A two-state switch's track (the delivery timeline's Swimlanes): the link accent while on, the
 * strong border's shades while off, and a fixed white thumb. Decorative fills - the switch's own
 * label and `aria-checked` carry its state - so no contrast check applies. */
export const switchOnBg = "bg-switch-on";
export const switchOffBg = "bg-line-strong";
export const switchThumbBg = "bg-on-accent";
/** The delivery timeline's brush: a translucent accent band between two accent rules while a drag
 * selects a window, fixed in both schemes and purely decorative. */
export const brushBand = "border-quote-accent/70 bg-quote-accent/15";

/** The delivery charts' bar fills: neutral where no target exists, met/missed against one, the
 *  faint p90 behind a median, the stub drawn on a day with nothing to measure, and the dashed
 *  target line. One token per role so the panel and the Pipeline page share one scale. */
export const chartBar = {
  neutral: "fill-accent",
  met: "fill-dot-success",
  missed: "fill-dot-danger",
  neutralFaint: "fill-callout-info-line",
  metFaint: "fill-callout-success-line",
  missedFaint: "fill-callout-danger-line",
  empty: "fill-chart-empty",
  targetLine: "stroke-chart-target",
} as const;

// ---------------------------------------------------------------------------------------------
// Spec block marks: editor decorations (`ProofEditorHandle.setBlockMarks`), never classes written
// into the editor's DOM
// ---------------------------------------------------------------------------------------------

/** A spec block a decision shaped that the decision has changed since: a dashed amber rule down
 *  its leading edge. The rule identifies the state, so it is registered as a UI boundary against
 *  the document's surface and canvas; the block's `title` says what it means. */
export const STALE_BLOCK_BORDER = THEME_COLORS["warning-line"];
export const staleBlockMark = "border-l-2 border-dashed border-l-warning-line pl-2";
registerText("stale block rule on surface", STALE_BLOCK_BORDER, SURFACE, 3);
registerText("stale block rule on canvas", STALE_BLOCK_BORDER, CANVAS, 3);
/** A spec block that changed since the version the person last read: a faint accent fill behind
 *  the document's own text. */
export const CHANGED_SINCE_READ_BG = THEME_COLORS["callout-info"];
export const changedSinceReadMark = "bg-callout-info";
registerText("primary text on a changed-since-read block", TEXT_PRIMARY, CHANGED_SINCE_READ_BG);
registerText("secondary text on a changed-since-read block", TEXT_SECONDARY, CHANGED_SINCE_READ_BG);
