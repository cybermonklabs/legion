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
import {
  badgeBlocking,
  calloutDangerBg,
  calloutWarningBg,
} from "@legion/design/theme/shell-classes";
import * as P from "./palette";
/** Dispatch-only class-role tokens from `styles.css`, paired with their light and dark
 *  swatches. The shared roles live in `@legion/design/theme/classes`'s `THEME_COLORS`. */
export const FEATURE_COLORS = {
  "icon-rail": pair(P.ICON_RAIL),
  "icon-rail-accent": pair(P.ICON_RAIL_ACCENT),
  "icon-rail-active": pair(P.ICON_RAIL_ACTIVE),
  "icon-rail-text": pair(P.ICON_RAIL_TEXT),
  "switch-on": pair(P.SKY_600, P.SKY_500),
  "badge-info-hover": THEME_COLORS["surface-hover"],
  "badge-info-outline": pair(P.SKY_300, P.SKY_800),
  "badge-info-edge": pair(P.SKY_200, P.SKY_800),
  "badge-danger-hover": THEME_COLORS["surface-hover"],
  "diff-removed-ink": pair(P.ROSE_950, P.ROSE_100),
  "search-hit-ink": pair(P.AMBER_950, P.AMBER_100),
  "success-strong": pair(P.EMERALD_600, P.EMERALD_400),
  "diff-added": pair(P.EMERALD_100, P.EMERALD_900),
  "diff-added-ink": pair(P.EMERALD_950, P.EMERALD_100),
  "status-connected": THEME_COLORS["surface-hover"],
  "chart-empty": pair(P.SLATE_300, P.SLATE_600),
  "chart-target": pair(P.SLATE_500, P.SLATE_300),
  "reference-line": pair(P.SKY_300),
  "rail-needs-you": pair(THEME_COLORS.attention.dark),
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

export const canvasFade = "bg-linear-to-b from-transparent to-bg";
export const titleEditBg = "bg-transparent! hover:bg-transparent!";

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
/** Rewrite badges keep their registered text on the sheet's neutral hovered surface. */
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

/** The icon rail the issue page draws in place of the navigation column (R14): the prototype's
 *  `#rail`, dark in both schemes, its current entry white on a lighter ground with an accent
 *  rule at its leading edge. */
export const iconRailBg = "bg-icon-rail";
export const iconRailText = "text-icon-rail-text";
export const iconRailHoverBg = "hover:bg-icon-rail-active";
export const iconRailActive =
  "bg-icon-rail-active text-on-accent shadow-[inset_3px_0_0_var(--color-icon-rail-accent)]";
export const iconRailAccentBg = "bg-icon-rail-accent";
registerText("icon rail text", FEATURE_COLORS["icon-rail-text"], FEATURE_COLORS["icon-rail"]);
registerText(
  "icon rail current entry",
  THEME_COLORS["on-accent"],
  FEATURE_COLORS["icon-rail-active"]
);
registerText(
  "icon rail text on hover",
  FEATURE_COLORS["icon-rail-text"],
  FEATURE_COLORS["icon-rail-active"]
);
registerText(
  "icon rail accent",
  FEATURE_COLORS["icon-rail-accent"],
  FEATURE_COLORS["icon-rail"],
  3
);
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
