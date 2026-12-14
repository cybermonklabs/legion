import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

/**
 * Classification of every key in `web/src/__tests__/shared-control-keys.txt` (captured from the
 * `want` table of the deleted class-string test of
 * `web/src/features/issue-page/shared-controls.options.test.tsx`).
 *
 * `mount` names either an entry of `EVERY_MOUNT` in
 * `web/src/features/issue-page/shared-controls.tooltips.test.tsx` or an own-mount id prefixed with
 * `OWN_MOUNT_PREFIX` (`"own:"`) for states that `EVERY_MOUNT` does not reach on its own.
 */

const OWN_MOUNT_PREFIX = "own:" as const;

export function isOwnMount(mount: string): boolean {
  return mount.startsWith(OWN_MOUNT_PREFIX);
}

export interface ExportedConstant {
  /** Path relative to `packages/dispatch`. */
  readonly module: string;
  /** Named export of `module`. */
  readonly constant: string;
  /** Property name when the export is an object or tuple (e.g. `approvalPill.approved`). */
  readonly property?: string;
}

export interface PageTokenColour {
  /** Key of `PAGE_COLORS` in `web/src/theme/classes.ts`. */
  readonly pageColor: string;
  /** Tailwind utility prefix combined with `pageColor` (e.g. `"bg-"` + `"page-failed"`). */
  readonly prefix: string;
}

export type OnPageColour = ExportedConstant | PageTokenColour;

export type HolderEntry =
  | {
      readonly kind: "shot";
      /** `"<route>/<id>"` matching `shotSections` in `e2e/visual-sections.ts`. */
      readonly section: string;
      readonly state: string;
      readonly mount: string;
    }
  | {
      readonly kind: "role" | "geometry";
      /** Path relative to `packages/dispatch`. */
      readonly file: string;
      readonly title: string;
      readonly state: string;
      readonly mount: string;
    }
  | (ExportedConstant & {
      readonly kind: "colour";
      readonly element: string;
      /** Additional exported constants on the same element (outside `NoTooltips`). */
      readonly also?: readonly ExportedConstant[];
      /** Colour constant(s) drawn inside `NoTooltips` when the component draws two sides. */
      readonly onPage?: OnPageColour | readonly OnPageColour[];
      /** Attribute that turns a `refused:` look on, asserted alongside its class tokens. */
      readonly refusedAttr?: "aria-disabled" | "disabled";
      readonly state: string;
      readonly mount: string;
    });

type ShotEntry = Extract<HolderEntry, { readonly kind: "shot" }>;

const CLASSES = "web/src/theme/classes.ts";
const SHELL = "web/src/theme/shell-classes.ts";
const REFUSABLE = "web/src/components/RefusableButton.tsx";

export const SHARED_CONTROL_HOLDERS: Readonly<Record<string, HolderEntry>> = {
  // ---------------------------------------------------------------------------
  // AgentName and AgentUnresponsiveNote
  // ---------------------------------------------------------------------------
  "AgentName inline link": {
    file: "web/src/features/refs/AgentName.test.tsx",
    kind: "role",
    mount: "AgentName, each state the registry reads and each shape",
    state: "inline session link to live conversation",
    title: "the name links to the session's live conversation, its id encoded",
  },
  "AgentName link": {
    kind: "shot",
    mount: "AgentName, each state the registry reads and each shape",
    section: "agents/list",
    state: "default session link to live conversation",
  },
  "AgentName live link": {
    file: "web/src/features/refs/AgentName.test.tsx",
    kind: "role",
    mount: "AgentName, each state the registry reads and each shape",
    state: "live conversation link beside a control-variant name",
    title: "the control variant keeps the host control and puts the live link beside it",
  },
  "AgentName mark, not running": {
    constant: "offlineDotBorder",
    element: "agent state mark (not running)",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { pageColor: "page-not-run", prefix: "border-" },
    state: "hollow slate ring for a session no longer listed",
  },
  "AgentName mark, running": {
    constant: "liveDotBg",
    element: "agent state mark (running)",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { constant: "pageSegmentDoneBg", module: SHELL },
    state: "filled emerald dot for a running session",
  },
  "AgentName mark, unknown": {
    constant: "unknownDotBorder",
    element: "agent state mark (unknown)",
    kind: "colour",
    module: SHELL,
    mount: "AgentName and ClaimChip, with no registry read",
    onPage: { pageColor: "page-not-run", prefix: "border-" },
    state: "dashed neutral ring when registry state is unknown",
  },
  "AgentName mark, unresponsive": {
    constant: "stalledDotBorder",
    element: "agent state mark (unresponsive)",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { pageColor: "page-waiting", prefix: "border-" },
    state: "amber ring for an unresponsive session",
  },
  AgentUnresponsiveNote: {
    constant: "inlineWarningText",
    element: "AgentUnresponsiveNote span",
    kind: "colour",
    module: CLASSES,
    mount:
      "AgentName, each state, a session nothing names, and an unresponsive note at a fixed heartbeat",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    state: "amber warning note beside an unresponsive session",
  },

  // ---------------------------------------------------------------------------
  // ApprovalChip (Reviews and Request changes dialogs)
  // ---------------------------------------------------------------------------
  "ApprovalChip no reviews": {
    constant: "textMutedOnSurface",
    element: "Reviews dialog empty state message",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-empty",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted empty state when a document has no reviews yet",
  },
  "ApprovalChip request Cancel": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "Cancel button in Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request Request changes": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    element: "Request changes dialog primary submit button",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "primary" },
    refusedAttr: "aria-disabled",
    state: "primary submit button refused when reason is empty",
  },
  "ApprovalChip request backdrop": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "modal backdrop behind Request changes dialog",
    title:
      "inside NoTooltips Escape closes the Request changes dialog while its change request is out and leaves the write going",
  },
  "ApprovalChip request dialog": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "Request changes dialog container",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request heading": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "Request changes dialog heading",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request label": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "Reason field label in Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request reason box": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    state: "growing reason textarea in Request changes dialog (two-line minimum on phone)",
    title:
      "on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only",
  },
  "ApprovalChip request refused": {
    constant: "dangerText",
    element: "Request changes dialog server refusal alert",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-request-refused",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger text alert when Request changes fails",
  },
  "ApprovalChip review": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "review entry line inside Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip review's reason": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "reviewer's markdown reason inside Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews Close": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "Close button in Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews backdrop": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "modal backdrop behind Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews dialog": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "Reviews dialog container",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews heading": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    state: "Reviews dialog heading",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews loading": {
    constant: "textMutedOnSurface",
    element: "Reviews dialog loading status",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-loading",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted loading line while reviews are fetched",
  },
  "ApprovalChip reviews unread": {
    constant: "dangerText",
    element: "Reviews dialog fetch error line",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-unread",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger error line when reviews fail to load",
  },

  // ---------------------------------------------------------------------------
  // ApprovalSteps
  // ---------------------------------------------------------------------------
  "ApprovalSteps Approve": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    element: "ApprovalSteps primary Approve button",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: { constant: "pageInkFill", module: SHELL },
    state: "filled primary Approve button with refused look while in flight",
  },
  "ApprovalSteps Not requested": {
    constant: "approvalPill",
    element: "ApprovalSteps Not requested pill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and a step not requested",
    onPage: [
      { constant: "pageHairBorder", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { constant: "pageMutedText", module: SHELL },
    ],
    property: "draft",
    state: "dashed neutral outline pill for an unrequested step",
  },
  "ApprovalSteps Request changes": {
    constant: "secondaryButtonDisabledText",
    element: "ApprovalSteps secondary Request changes button",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
    state: "secondary Request changes button with refused text styling",
  },
  "ApprovalSteps chip": {
    constant: "approvalPill",
    element: "ApprovalSteps awaiting approval chip",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "awaiting",
    state: "amber awaiting-approval outline chip in step list",
  },
  "ApprovalSteps entry": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    state: "individual step list item",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },
  "ApprovalSteps list": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    state: "Approvals ordered step list",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },
  "ApprovalSteps list's host": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "geometry",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    state: "outer flex column host around Approvals list and reasons",
    title: "ApprovalSteps at its default layout draws main's list",
  },
  "ApprovalSteps reason": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    state: "changes-requested step reason line",
    title: "a changes-requested step says who sent it back, on which version, and why",
  },
  "ApprovalSteps step name": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    state: "step label preceding its approval chip",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },

  // ---------------------------------------------------------------------------
  // AskCard and UnsentReply
  // ---------------------------------------------------------------------------
  "AskCard Answer": {
    constant: "splitButtonRefusedAction",
    element: "AskCard split button's Answer",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-no-options",
    onPage: { pageColor: "page-quiet", prefix: "refused:text-" },
    refusedAttr: "aria-disabled",
    state: "split button's Answer refused while an ask with no options has an empty box",
  },
  "AskCard Answer with it anyway": {
    constant: "secondaryButtonDisabledText",
    element: "AskCard secondary Answer with it anyway button",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-question-shaped",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "secondary" },
    state: "secondary button with refused styling in question-shaped answer choice",
  },
  "AskCard Ask back": {
    also: [
      { constant: "textSecondaryOnSurface", module: SHELL },
      { constant: "menuItemActiveBg", module: CLASSES },
    ],
    constant: "menuItemRefusedText",
    element: "AskCard menu's Ask back item",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-no-options",
    onPage: [
      { constant: "pageInkText", module: SHELL },
      { pageColor: "page-quiet", prefix: "refused:text-" },
    ],
    refusedAttr: "aria-disabled",
    state: "menu's Ask back refused while an ask with no options has an empty box",
  },
  "AskCard Ask back instead": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    element: "AskCard primary Ask back instead button",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-question-shaped",
    onPage: { constant: "pageInkFill", module: SHELL },
    state: "filled primary Ask back instead button with refused look",
  },
  "AskCard Cancel, changing an answer": {
    constant: "secondaryButtonDisabledText",
    element: "AskCard Cancel button while changing an answer",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-changing",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
    state: "secondary Cancel button with refused styling while changing an answer",
  },
  "AskCard answer box": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "growing answer textarea (two-line minimum on phone)",
    title:
      "on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only",
  },
  "AskCard answer label": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "label wrapping AskCard answer textarea",
    title:
      "the answer box stands in place under the options with the split button's action, and Save answer beside Cancel while an answer changes",
  },
  "AskCard approval document": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open approval request, compact",
    state: "link to the approval request's document and version",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard approval requested": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open approval request, compact",
    state: "Approval requested mark on first line",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard asker": {
    kind: "shot",
    mount: "AskCard, an open blocking question with its session's handles open",
    section: "inbox/page",
    state: "asker disclosure button toggling copy handles",
  },
  "AskCard asker's name": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "asker AgentName span aligned with copy-box baseline",
    title:
      "on a phone the Inbox card's copy control is on the label's line above the question's words, the asker's name is drawn whole and the answer box is two lines tall, whoever's turn it is @phone",
  },
  "AskCard block link": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "own:askcard-decision",
    state: "Open in document link for a block decision ask",
    title:
      "an anchored ask draws its quote and its document, and a block ask its Open in document link",
  },
  "AskCard bullet": {
    constant: "pageKindBullet",
    element: "AskCard question kind bullet",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    property: "question",
    state: "question kind bullet colour",
  },
  "AskCard card": {
    constant: "askUrgencyBlockingBorder",
    element: "AskCard blocking urgency left accent border",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    onPage: { pageColor: "page-failed", prefix: "border-l-" },
    state: "blocking urgency left border accent on card",
  },
  "AskCard compact card": {
    constant: "askUrgencyHighBorder",
    element: "AskCard compact high urgency left accent border",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open approval request, compact",
    onPage: { pageColor: "page-waiting", prefix: "border-l-" },
    state: "high urgency left border accent on compact card",
  },
  "AskCard compact urgency notch": {
    constant: "badgeHigh",
    element: "AskCard compact record's high urgency notch",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-compact-record",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    property: "text",
    state: "amber HIGH urgency notch over a settled high-urgency compact card",
  },
  "AskCard hand-on badge": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "hand-on unset badge AskHandOn draws beside a card",
    kind: "colour",
    module: CLASSES,
    mount: "own:askhandon-nobody",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
    state: "muted badge when ask is handed to nobody",
  },
  "AskCard hand-on line": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "turn line under ask body, its hand-on and decline in the card's menu",
    title:
      "an open question names whose turn it is only where it is not the reader's, and its menu holds Hand this question to… and Decline to answer",
  },
  "AskCard handed on": {
    file: "web/src/features/inbox/AskCard.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "plain text naming who handed the ask on",
    title:
      "a hand-on reads the ask's thread again, so a card reading that thread follows the write",
  },
  "AskCard handles line": {
    file: "web/src/__tests__/ask-card.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "session copy-handles row opened from asker toggle",
    title: "AskCard copies its tmux target and confirms success",
  },
  "AskCard kind": {
    constant: "pageKindTag",
    element: "AskCard question kind tag",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    property: "question",
    state: "question kind label in question colour",
  },
  "AskCard question changed": {
    constant: "inlineWarningText",
    element: "AskCard question-changed warning",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-question-changed",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    state: "amber warning when the question was edited while answering",
  },
  "AskCard reason label": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an approval a person asked for, with Request changes picked",
    state: "Reason (required) label when Request changes is selected",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard submit hint": {
    constant: "textMutedOnSurface",
    element: "AskCard refused submit hint line",
    kind: "colour",
    module: SHELL,
    mount: "AskCard, an approval a person asked for, with Request changes picked",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted refusal hint line shown under answer box",
  },
  "AskCard turn": {
    kind: "shot",
    mount: "AskCard, an open blocking question with its session's handles open",
    section: "issue-dashboard/waiting",
    state: "turn indicator label when waiting on human",
  },
  "AskCard turn line": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    state: "single-line flex container for turn indicator",
    title:
      "the Inbox card's copy control is on the label's line at the end of its first line, whoever's turn it is",
  },
  "AskCard turn, an agent's": {
    file: "web/src/features/doc/ProofDocument.decisions.test.tsx",
    kind: "role",
    mount: "own:askcard-agents-turn",
    state: "turn indicator label when waiting on an agent",
    title:
      "after Ask back on a decision block, the hosted card's turn label follows the refetched issue asks to the agent's turn",
  },
  "AskCard unsent answer": {
    file: "web/src/features/inbox/AskCard.test.tsx",
    kind: "role",
    mount: "own:askcard-unsent-answer",
    state: "read-only unsent answer box when ask closes",
    title: "a question closed under the reader keeps their unsent answer, out of the form",
  },
  "AskCard unsent answer note": {
    constant: "textMutedOnSurface",
    element: "AskCard unsent answer explanation note",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-unsent-answer",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted explanation line above preserved unsent answer",
  },
  "AskCard unsent answer words": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askcard-unsent-answer",
    state: "preserved unsent answer text body",
    title:
      "inside NoTooltips an unsent answer draws in the page's colours, and its words break anywhere",
  },
  "AskCard urgency notch": {
    constant: "badgeBlocking",
    element: "AskCard record's blocking urgency notch",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-unsent-answer",
    onPage: { constant: "pageFailedText", module: CLASSES },
    property: "text",
    state: "rose BLOCKING urgency notch over a settled blocking card",
  },
  "AskThread unsent reply": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askthread-unsent-reply",
    state: "read-only unsent reply box when settled ask reopens",
    title:
      "inside NoTooltips an unsent reply draws in the page's colours, and its words break anywhere",
  },
  "AskThread unsent reply note": {
    constant: "textMutedOnSurface",
    element: "AskThread unsent reply explanation note",
    kind: "colour",
    module: SHELL,
    mount: "own:askthread-unsent-reply",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted explanation line above preserved unsent reply",
  },
  "AskThread unsent reply words": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askthread-unsent-reply",
    state: "preserved unsent reply text body",
    title:
      "inside NoTooltips an unsent reply draws in the page's colours, and its words break anywhere",
  },

  // ---------------------------------------------------------------------------
  // AssigneeControl and PriorityControl
  // ---------------------------------------------------------------------------
  "AssigneeControl badge, assigned": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    element: "AssigneeControl assigned badge",
    kind: "colour",
    module: CLASSES,
    mount: "AssigneeControl, both variants, assigned and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "sky primary tint for an assigned issue",
  },
  "AssigneeControl badge, unassigned": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "AssigneeControl unassigned badge",
    kind: "colour",
    module: CLASSES,
    mount: "AssigneeControl, both variants, assigned and not",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
    state: "muted slate badge for an unassigned issue",
  },
  "AssigneeControl wrapper": {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "AssigneeControl, both variants, assigned and not",
    state: "touch-sized wrapper around assignee select overlay",
    title: "with touch the floor holds @phone",
  },

  // ---------------------------------------------------------------------------
  // ClaimChip
  // ---------------------------------------------------------------------------
  "ClaimChip age": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "relative age timestamp inside claim chip",
    title: "a claimed issue names its holder and releases the claim from the header",
  },
  "ClaimChip dot": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
    state: "separator dot before claim age",
  },
  "ClaimChip holder": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "claim holder AgentName inside chip",
    title: "the claim shows the holder's live title, not the one stamped on the claim",
  },
  "ClaimChip holder group": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
    state: "single-line flex group holding Claimed by and holder name",
  },
  "ClaimChip lapsed dot": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "separator dot before not running label",
    title: "a holder the registry no longer lists reads as not running",
  },
  "ClaimChip not running": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "not running status text on lapsed claim chip",
    title: "a holder the registry no longer lists reads as not running",
  },
  "ClaimChip since group": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
    state: "wrapping group holding age and liveness notes",
  },
  "ClaimChip unresponsive": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "unresponsive since text on stalled holder claim chip",
    title:
      "a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free",
  },
  "ClaimChip unresponsive dot": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    state: "separator dot before unresponsive note",
    title:
      "a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free",
  },
  "ClaimChip, held": {
    also: [{ constant: "textSecondaryOnSurface", module: SHELL }],
    constant: "surfaceMutedStrongBg",
    element: "ClaimChip held pill",
    kind: "colour",
    module: CLASSES,
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    onPage: [
      { constant: "pageMarkBg", module: CLASSES },
      { constant: "pageInkText", module: SHELL },
    ],
    state: "strong selected-label fill for an actively held claim",
  },
  "ClaimChip, lapsed": {
    also: [{ constant: "textMutedOnSurfaceMuted", module: SHELL }],
    constant: "surfaceMutedBg",
    element: "ClaimChip lapsed pill",
    kind: "colour",
    module: SHELL,
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    state: "muted label fill for a lapsed claim free to take",
  },

  // ---------------------------------------------------------------------------
  // ConnectionDot
  // ---------------------------------------------------------------------------
  "ConnectionDot connected": {
    constant: "connectionDotConnected",
    element: "ConnectionDot connected dot",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageSegmentDoneBg", module: SHELL },
    state: "emerald fill for connected document socket",
  },
  "ConnectionDot connecting": {
    constant: "connectionDotConnecting",
    element: "ConnectionDot connecting dot",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageWaitingBg", module: CLASSES },
    state: "amber fill while connecting to document",
  },
  "ConnectionDot failed": {
    constant: "connectionDotFailed",
    element: "ConnectionDot failed dot",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { pageColor: "page-failed", prefix: "bg-" },
    state: "rose fill when document connection failed",
  },
  "ConnectionDot notice": {
    constant: "textMutedOnSurface",
    element: "ConnectionDot pending-edit notice text",
    kind: "colour",
    module: SHELL,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted pending-edit notice beside offline dot",
  },
  "ConnectionDot offline": {
    constant: "connectionDotOffline",
    element: "ConnectionDot offline dot",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { pageColor: "page-not-run", prefix: "bg-" },
    state: "slate fill when document socket is offline",
  },

  // ---------------------------------------------------------------------------
  // CopyButton
  // ---------------------------------------------------------------------------
  "CopyButton copied": {
    constant: "successText",
    element: "CopyButton Copied live status",
    kind: "colour",
    module: CLASSES,
    mount: "CopyButton, copied and refused",
    onPage: { constant: "pageStatusDoneText", module: CLASSES },
    state: "emerald success confirmation after copying",
  },
  "CopyButton failed": {
    constant: "dangerText",
    element: "CopyButton Copy failed live status",
    kind: "colour",
    module: SHELL,
    mount: "CopyButton, copied and refused",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "rose danger notice when clipboard copy fails",
  },
  "CopyButton failed value": {
    file: "web/src/components/CopyButton.test.tsx",
    kind: "role",
    mount: "own:copybutton-failed-value",
    state: "selectable code element printing value on copy failure",
    title: "CopyButton reports a failure when neither clipboard path can copy",
  },
  "CopyButton, icon": {
    kind: "shot",
    mount: "CopyButton, copied and refused",
    section: "issue-dashboard/issue-header",
    state: "icon-only copy button",
  },
  "CopyButton, labelled": {
    kind: "shot",
    mount: "CopyButton, copied and refused",
    section: "agents/list",
    state: "labelled monospace copy button",
  },

  // ---------------------------------------------------------------------------
  // GitHubLink
  // ---------------------------------------------------------------------------
  "GitHubLink checks": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "GitHubLink pull request checks pill",
    kind: "colour",
    module: CLASSES,
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "neutral pill showing pull request checks status",
  },
  "GitHubLink link": {
    file: "web/src/features/issue/GitHubLink.test.tsx",
    kind: "role",
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    state: "unfurled GitHub issue or PR anchor link",
    title: "a pull request whose checks could not be read says so beside its title and state",
  },
  "GitHubLink state": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "GitHubLink issue state pill",
    kind: "colour",
    module: CLASSES,
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "neutral pill showing GitHub issue state (open)",
  },
  "GitHubLink state, merged": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "GitHubLink merged pull request state pill",
    kind: "colour",
    module: CLASSES,
    mount: "own:github-merged",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "neutral pill showing merged pull request state",
  },

  // ---------------------------------------------------------------------------
  // IssueComponentsLine
  // ---------------------------------------------------------------------------
  "IssueComponentsLine chip": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    element: "IssueComponentsLine active component chip",
    kind: "colour",
    module: CLASSES,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "sky primary pill for a live attached component",
  },
  "IssueComponentsLine inherited from": {
    constant: "textMutedOnSurface",
    element: "IssueComponentsLine inherited-from qualifier",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted qualifier naming ancestor issue",
  },
  "IssueComponentsLine inherited link": {
    file: "web/src/features/issue/IssueComponentsLine.test.tsx",
    kind: "role",
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    state: "link to ancestor issue components are inherited from",
    title:
      "IssueComponentsLine lists an explicit set as chips, marks retired ids, and links the ancestor it came from",
  },
  "IssueComponentsLine line": {
    file: "web/src/features/issue/IssueComponentsLine.test.tsx",
    kind: "role",
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    state: "wrapping components container row",
    title:
      "IssueComponentsLine lists an explicit set as chips, marks retired ids, and links the ancestor it came from",
  },
  "IssueComponentsLine none": {
    constant: "textMutedOnSurface",
    element: "IssueComponentsLine explicit none attachment",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted text for explicit None attachment with reason",
  },
  "IssueComponentsLine not attached": {
    constant: "textMutedOnSurface",
    element: "IssueComponentsLine Not attached text",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted text when issue has no attached components",
  },
  "IssueComponentsLine refusal": {
    constant: "dangerText",
    element: "IssueComponentsLine save refusal alert",
    kind: "colour",
    module: SHELL,
    mount: "own:components-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger alert when saving components fails",
  },
  "IssueComponentsLine retired chip": {
    also: [{ constant: "badgeHigh", module: CLASSES, property: "text" }],
    constant: "badgeHigh",
    element: "IssueComponentsLine retired component chip",
    kind: "colour",
    module: CLASSES,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "bg",
    state: "amber pill distinguishing retired component id",
  },

  // ---------------------------------------------------------------------------
  // IssueLabels
  // ---------------------------------------------------------------------------
  "IssueLabels chip": {
    kind: "shot",
    mount: "IssueLabels, its chips and its picker open",
    section: "issue-dashboard/issue-header",
    state: "issue label pill chip",
  },
  "IssueLabels line": {
    file: "e2e/labels.e2e.ts",
    kind: "geometry",
    mount: "IssueLabels, its chips and its picker open",
    state: "wrapping label list in issue header",
    title:
      "twelve thirty-character labels wrap in the header, ten then +2, without widening the page",
  },
  "IssueLabels rail line": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "IssueLabels, with no labels, and saving",
    state: "compact rail-variant label container",
    title: "inside NoTooltips the empty labels control says Add a label",
  },
  "IssueLabels trigger": {
    constant: "secondaryButtonDisabledText",
    element: "IssueLabels picker trigger button",
    kind: "colour",
    module: SHELL,
    mount: "IssueLabels, with no labels, and saving",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
      { pageColor: "page-quiet", prefix: "refused:text-" },
    ],
    refusedAttr: "aria-disabled",
    state: "secondary trigger button with refused look while saving labels",
  },

  // ---------------------------------------------------------------------------
  // IssuePriorityLine
  // ---------------------------------------------------------------------------
  "IssuePriorityLine chip": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    element: "IssuePriorityLine own priority chip",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
    property: "bg",
    state: "sky primary chip for issue's own priority",
  },
  "IssuePriorityLine inherited chip": {
    also: [{ constant: "borderStrong", module: SHELL }],
    constant: "textMutedOnCanvas",
    element: "IssuePriorityLine inherited priority chip",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
    state: "dashed muted chip distinguishing inherited priority",
  },
  "IssuePriorityLine line": {
    file: "web/src/features/priorities/IssuePriorityLine.test.tsx",
    kind: "geometry",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    state: "wrapping Advances group container",
    title: "on a phone the trigger follows the chips' group, whose last entry is a chip or a +N",
  },
  "IssuePriorityLine link": {
    file: "web/src/features/priorities/IssuePriorityLine.test.tsx",
    kind: "role",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    state: "priority link wrapping chip with accessible priority title",
    title:
      "the line names the priority an issue advances, by its order and title, and links to its page",
  },
  "IssuePriorityLine not saved": {
    constant: "dangerText",
    element: "IssuePriorityLine failed save alert",
    kind: "colour",
    module: SHELL,
    mount: "own:priority-line-not-saved",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger alert when saving advances fails",
  },
  "IssuePriorityLine priorities unread": {
    constant: "dangerText",
    element: "IssuePriorityLine unread priorities alert",
    kind: "colour",
    module: SHELL,
    mount: "IssuePriorityLine, at the cap, with its priorities unread",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger alert when priorities list fails to load",
  },
  "IssuePriorityLine trigger": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "geometry",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    state: "priority picker trigger hit area sized to Details siblings",
    title: "the priorities' trigger has the height of its siblings in Details",
  },
  "IssuePriorityLine trigger square": {
    constant: "secondaryButtonGroupDisabledText",
    element: "IssuePriorityLine trigger inner + square",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
    state: "bordered + square dimmed via group-refused when trigger is disabled",
  },

  // ---------------------------------------------------------------------------
  // Pill, LabelPill, StatusPill
  // ---------------------------------------------------------------------------
  "LabelPill, selected": {
    also: [{ constant: "textSecondaryOnSurface", module: SHELL }],
    constant: "surfaceMutedStrongBg",
    element: "LabelPill selected fill",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: [
      { constant: "pageMarkBg", module: CLASSES },
      { constant: "pageInkText", module: SHELL },
    ],
    state: "stronger selected fill distinguishing selected LabelPill from resting Pill",
  },
  Pill: {
    also: [{ constant: "textMutedOnSurfaceMuted", module: SHELL }],
    constant: "surfaceMutedBg",
    element: "Pill default neutral label fill",
    kind: "colour",
    module: SHELL,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    state: "muted default Pill fill and text",
  },
  StatusPill: {
    also: [{ constant: "statusPill", module: CLASSES, property: "text" }],
    constant: "statusPill",
    element: "StatusPill container",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "neutral status pill fill and high-contrast label text",
  },
  "StatusPill dot": {
    constant: "statusPillDot",
    element: "StatusPill leading dot",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { pageColor: "page-quiet", prefix: "bg-" },
    state: "decorative status dot fill inside StatusPill",
  },

  // ---------------------------------------------------------------------------
  // MultiSelect
  // ---------------------------------------------------------------------------
  "MultiSelect checkbox": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "decorative checkmark box inside multi-select option",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect clear": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "Clear foot button emptying selection",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect clear's host": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "geometry",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "sticky footer container keeping Clear visible while scrolling",
    title:
      "the arrows scroll a multi-select's list the least that shows the option they mark active whole above its Clear foot",
  },
  "MultiSelect empty": {
    constant: "textMutedOnSurface",
    element: "MultiSelect empty message",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with nothing to pick",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "muted empty state when no options match or exist",
  },
  "MultiSelect option detail": {
    constant: "textMutedOnSurface",
    element: "MultiSelect option trailing detail",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageMutedText", module: SHELL },
    state: "muted secondary detail count at end of option row",
  },
  "MultiSelect option label": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "option label text inside listbox row",
    title:
      "optionLabel renders the row text and the search matches it while the value stays the key",
  },
  "MultiSelect panel": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "portalled popover panel holding search and listbox",
    title:
      "the trigger names the open list's panel, the host's marks are on the trigger and the text box, and focusOnOpen false leaves the focus",
  },
  "MultiSelect refusal": {
    constant: "dangerText",
    element: "MultiSelect validation error alert",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger alert below listbox for rejected input",
  },
  "MultiSelect row": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "resting option row in listbox",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect row, active": {
    also: [{ constant: "selectedCardBorder", module: CLASSES }],
    constant: "selectedCardBg",
    element: "MultiSelect active option row",
    kind: "colour",
    module: CLASSES,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageMarkBg", module: CLASSES },
    state: "sky selected highlight marking keyboard-active option row",
  },
  "MultiSelect search": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "search combobox input inside popover",
    title: "the search narrows the rows and arrows, Enter and Escape drive them from the input",
  },
  "MultiSelect search's host": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "geometry",
    mount: "MultiSelect, open with a pick, details and a refusal",
    state: "sticky header wrapping search input above scrolled rows",
    title:
      "ArrowDown and ArrowUp scroll the list the least that shows the option they mark active whole below its text box, and scroll nothing else",
  },
  "MultiSelect trigger": {
    kind: "shot",
    mount: "MultiSelect, open with a pick, details and a refusal",
    section: "agents/filters",
    state: "closed MultiSelect trigger button",
  },

  // ---------------------------------------------------------------------------
  // PinButton
  // ---------------------------------------------------------------------------
  "PinButton, pinned": {
    constant: "primaryButtonBg",
    element: "PinButton pinned state",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: { constant: "pageInkFill", module: SHELL },
    state: "filled primary colour for pressed/pinned state",
  },
  "PinButton, quiet": {
    constant: "textMutedHoverToSecondary",
    element: "PinButton quiet resting state",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: { constant: "pageQuietText", module: SHELL },
    state: "borderless muted look for inline turn pin button",
  },
  "PinButton, unpinned": {
    also: [{ constant: "secondaryButtonText", module: SHELL }],
    constant: "secondaryButtonBorder",
    element: "PinButton unpinned resting state",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
    state: "bordered neutral look for unpinned state",
  },

  // ---------------------------------------------------------------------------
  // PriorityControl
  // ---------------------------------------------------------------------------
  "PriorityControl badge, P0": {
    also: [{ constant: "badgeBlocking", module: SHELL, property: "text" }],
    constant: "badgeBlocking",
    element: "PriorityControl P0 badge",
    kind: "colour",
    module: SHELL,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "rose urgent badge for P0 priority",
  },
  "PriorityControl badge, P1": {
    also: [{ constant: "badgeHigh", module: CLASSES, property: "text" }],
    constant: "badgeHigh",
    element: "PriorityControl P1 badge",
    kind: "colour",
    module: CLASSES,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "amber high-priority badge for P1 priority",
  },
  "PriorityControl badge, none": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    element: "PriorityControl unset priority badge",
    kind: "colour",
    module: CLASSES,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
    state: "muted slate badge when issue has no priority",
  },
  "PriorityControl wrapper": {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    state: "touch-sized wrapper around priority select overlay",
    title: "with touch the floor holds @phone",
  },

  // ---------------------------------------------------------------------------
  // ProofDocument
  // ---------------------------------------------------------------------------
  "ProofDocument Next open decision": {
    file: "e2e/ask-blocks.e2e.ts",
    kind: "role",
    mount: "ProofDocument, two open decisions and a block's references",
    state: "next open decision button in navigator",
    title: "open decision navigation cycles through the available decisions",
  },
  "ProofDocument Rebuild": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "ProofDocument, a history that cannot load",
    state: "Rebuild from the latest version button on unloadable document",
    title: "inside NoTooltips Rebuild keeps its focus until the rebuilt document is read",
  },
  "ProofDocument block references": {
    also: [{ constant: "badgeMed", module: CLASSES, property: "text" }],
    constant: "badgeMed",
    element: "ProofDocument block references count button",
    kind: "colour",
    module: CLASSES,
    mount: "ProofDocument, two open decisions and a block's references",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "sky count pill button marking references on a block",
  },
  "ProofDocument load failure": {
    constant: "dangerText",
    element: "ProofDocument load failure message",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-load-failure",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger error message when document text fails to load",
  },
  "ProofDocument open decision link": {
    kind: "shot",
    mount: "ProofDocument, two open decisions and a block's references",
    section: "issue-spec/decisions",
    state: "link to current open decision block",
  },
  "ProofDocument open decisions": {
    also: [{ constant: "badgeMed", module: CLASSES, property: "text" }],
    constant: "badgeMed",
    element: "ProofDocument open decisions count pill",
    kind: "colour",
    module: CLASSES,
    mount: "ProofDocument, two open decisions and a block's references",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
    state: "sky badge showing open decision count",
  },
  "ProofDocument open decisions navigator": {
    kind: "shot",
    mount: "ProofDocument, two open decisions and a block's references",
    section: "issue-spec/decisions",
    state: "open decisions navigation bar above document",
  },
  "ProofDocument read line": {
    file: "web/src/features/doc/ProofDocument.spec-marks.test.tsx",
    kind: "role",
    mount: "own:proofdoc-read-line",
    state: "changed-since-last-read status line",
    title:
      "the Spec tab marks stale and changed blocks through the editor, names the changed sections, then records the version it shows",
  },
  "ProofDocument rebuild failure": {
    constant: "dangerText",
    element: "ProofDocument rebuild mutation failure text",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-rebuild-failure",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger error text when document rebuild fails",
  },
  "ProofDocument rebuild refusal": {
    constant: "dangerText",
    element: "ProofDocument unloadable history refusal text",
    kind: "colour",
    module: SHELL,
    mount: "ProofDocument, a history that cannot load",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger error text when stored history cannot load",
  },
  "ProofDocument repair refusal": {
    constant: "dangerText",
    element: "ProofDocument outside-schema refusal text",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-repair-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger error text when document contains nodes outside schema",
  },

  // ---------------------------------------------------------------------------
  // RefusableButton
  // ---------------------------------------------------------------------------
  "RefusableButton primary": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    element: "RefusableButton primary refused button",
    kind: "colour",
    module: SHELL,
    mount: "RefusableButton, primary refused and compact secondary",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "primary" },
    refusedAttr: "aria-disabled",
    state: "primary RefusableButton with refused state colours and aria-disabled",
  },
  "RefusableButton secondary-compact": {
    constant: "secondaryButtonDisabledText",
    element: "RefusableButton secondary-compact button",
    kind: "colour",
    module: SHELL,
    mount: "RefusableButton, primary refused and compact secondary",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "secondary-compact" },
    state: "compact secondary RefusableButton with refused state styling",
  },

  // ---------------------------------------------------------------------------
  // RepoControl
  // ---------------------------------------------------------------------------
  "RepoControl box, inherited": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "list trigger whose badge shows the inherited repository, described as inherited",
    title:
      "RepoControl lists the project's default repository, shows the resolved one, and patches repo",
  },
  "RepoControl box, its own": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "list trigger whose badge shows the issue's own repository",
    title:
      "RepoControl lists the project's default repository, shows the resolved one, and patches repo",
  },
  "RepoControl clear": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "Inherit row of the list, which restores repository inheritance",
    title: "RepoControl sends null for Inherit",
  },
  "RepoControl description": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "screen-reader description naming resolved repository",
    title: "RepoControl describes the %s repository",
  },
  "RepoControl line": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "geometry",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "wrapping repository row so the server's refusal moves below the badge",
    title:
      "RepoControl's line wraps, and the server's refusal is an item of its own beside a badge that narrows to the line",
  },
  "RepoControl refusal": {
    constant: "dangerText",
    element: "RepoControl validation refusal alert",
    kind: "colour",
    module: SHELL,
    mount: "own:repo-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
    state: "danger alert for invalid owner/name repository input",
  },
  "RepoControl wrapper": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "geometry",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    state: "tap-target wrapper around the list trigger, narrowing to the line",
    title:
      "RepoControl's line wraps, and the server's refusal is an item of its own beside a badge that narrows to the line",
  },

  // ---------------------------------------------------------------------------
  // RouteReach
  // ---------------------------------------------------------------------------
  RouteReachUnknownMarker: {
    constant: "textMutedOnSurface",
    element: "RouteReachUnknownMarker span",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    state: "muted marker when Envoy listener could not judge route reach",
  },
  UnreachableRouteMarker: {
    also: [
      { constant: "calloutWarningBg", module: SHELL },
      { constant: "calloutWarningText", module: SHELL },
    ],
    constant: "calloutWarningBorder",
    element: "UnreachableRouteMarker warning chip",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    state: "amber warning chip when route reaches nobody",
  },
  UnresponsiveRouteMarker: {
    constant: "textMutedOnSurface",
    element: "UnresponsiveRouteMarker span",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    state: "muted marker when route holder is unresponsive but still reached",
  },

  // ---------------------------------------------------------------------------
  // SubscribedAgents
  // ---------------------------------------------------------------------------
  "SubscribedAgents heading": {
    file: "web/src/features/issue/IssuePage.test.tsx",
    kind: "role",
    mount: "SubscribedAgents, one removable and one subscribed more widely",
    state: "Subscribed agents section heading",
    title: "IssuePage hides the Subscribed agents header when there are no subscribers",
  },

  // ---------------------------------------------------------------------------
  // approvalPillClassName (5 approval states) and badgeSelectWrapper
  // ---------------------------------------------------------------------------
  "approvalPillClassName approved": {
    constant: "approvalPill",
    element: "approval pill (approved)",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: [
      { constant: "pageStatusDoneText", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { pageColor: "page-passed", prefix: "border-" },
    ],
    property: "approved",
    state: "emerald outline and text for approved state",
  },
  "approvalPillClassName awaiting": {
    constant: "approvalPill",
    element: "approval pill (awaiting)",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "awaiting",
    state: "amber outline and text for awaiting-approval state",
  },
  "approvalPillClassName changes_requested": {
    constant: "approvalPill",
    element: "approval pill (changes_requested)",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, the Reviews dialog",
    onPage: [
      { constant: "pageFailedText", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { pageColor: "page-failed", prefix: "border-" },
    ],
    property: "changes_requested",
    state: "rose outline and text for changes-requested state",
  },
  "approvalPillClassName draft": {
    constant: "approvalPill",
    element: "approval pill (draft)",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and a step not requested",
    onPage: [
      { constant: "pageHairBorder", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { constant: "pageMutedText", module: SHELL },
    ],
    property: "draft",
    state: "dashed neutral outline for draft / not-requested state",
  },
  "approvalPillClassName stale": {
    constant: "approvalPill",
    element: "approval pill (stale)",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "stale",
    state: "amber outline and text for stale approval state",
  },
  badgeSelectWrapper: {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "AssigneeControl, both variants, assigned and not",
    state: "shared touch-sized badge-select wrapper class",
    title: "with touch the floor holds @phone",
  },
};

/** The route and the section id a `shot` entry's `"<route>/<id>"` names; undefined where its
 *  `section` has no `/`, or nothing before or after the first one. */
export function shotSectionOf(
  entry: ShotEntry
): { readonly route: string; readonly id: string } | undefined {
  const slash = entry.section.indexOf("/");
  if (slash <= 0 || slash === entry.section.length - 1) return undefined;
  return { id: entry.section.slice(slash + 1), route: entry.section.slice(0, slash) };
}

const dispatchRoot = join(import.meta.dir, "..", "..", "..");
const titlesByFile = new Map<string, ReadonlySet<string> | undefined>();

/** The literal titles of the tests declared in `relFile`, a path relative to `packages/dispatch`,
 *  read once per file and process; undefined where no file is there. */
export function titlesIn(relFile: string): ReadonlySet<string> | undefined {
  if (!titlesByFile.has(relFile)) {
    titlesByFile.set(relFile, readTestTitles(join(dispatchRoot, relFile)));
  }
  return titlesByFile.get(relFile);
}

/**
 * Reads the literal title (a string or a no-substitution template literal) of every test that
 * `absoluteFilePath` declares with `test(...)` or `it(...)`, or with `test.each(rows)(...)` or
 * `it.each(rows)(...)`: its title first and its body a function after it, so a `test.describe` or
 * a `test.step` is no test. The census reads tests in the e2e program (`testCalls`), which this
 * program cannot import. Undefined where no file is at the path.
 */
function readTestTitles(absoluteFilePath: string): ReadonlySet<string> | undefined {
  let sourceText: string;
  try {
    // census: checks how source is written: reads test file AST to verify each classified holder row title still exists in its file
    sourceText = readFileSync(absoluteFilePath, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
  const kind = absoluteFilePath.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sourceFile = ts.createSourceFile(
    absoluteFilePath,
    sourceText,
    ts.ScriptTarget.Latest,
    false,
    kind
  );
  const titles = new Set<string>();
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node)) {
      const called = node.expression;
      const callee =
        ts.isCallExpression(called) &&
        ts.isPropertyAccessExpression(called.expression) &&
        called.expression.name.text === "each"
          ? called.expression.expression
          : called;
      const [title, ...rest] = node.arguments;
      if (
        ts.isIdentifier(callee) &&
        (callee.text === "test" || callee.text === "it") &&
        title !== undefined &&
        (ts.isStringLiteral(title) || ts.isNoSubstitutionTemplateLiteral(title)) &&
        rest.some((body) => ts.isArrowFunction(body) || ts.isFunctionExpression(body))
      ) {
        titles.add(title.text);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(sourceFile);
  return titles;
}
