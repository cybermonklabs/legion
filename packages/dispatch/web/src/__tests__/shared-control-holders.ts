import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

/**
 * Classification of every key in `web/src/__tests__/shared-control-keys.txt`.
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
      readonly mount: string;
    }
  | {
      readonly kind: "role" | "geometry";
      /** Path relative to `packages/dispatch`. */
      readonly file: string;
      readonly title: string;
      readonly mount: string;
    }
  | (ExportedConstant & {
      readonly kind: "colour";
      /** Additional exported constants on the same element (outside `NoTooltips`). */
      readonly also?: readonly ExportedConstant[];
      /** Colour constant(s) drawn inside `NoTooltips` when the component draws two sides. */
      readonly onPage?: OnPageColour | readonly OnPageColour[];
      /** Attribute that turns a `refused:` look on, asserted alongside its class tokens. */
      readonly refusedAttr?: "aria-disabled" | "disabled";
      readonly mount: string;
    });

type ShotEntry = Extract<HolderEntry, { readonly kind: "shot" }>;

const CLASSES = "web/src/theme/classes.ts";
const SHELL = "web/src/theme/shell-classes.ts";
const REFUSABLE = "web/src/components/RefusableButton.tsx";

export const SHARED_CONTROL_HOLDERS: Readonly<Record<string, HolderEntry>> = {
  "AgentName inline link": {
    file: "web/src/features/refs/AgentName.test.tsx",
    kind: "role",
    mount: "AgentName, each state the registry reads and each shape",
    title: "the name links to the session's live conversation, its id encoded",
  },
  "AgentName link": {
    kind: "shot",
    mount: "AgentName, each state the registry reads and each shape",
    section: "agents/list",
  },
  "AgentName live link": {
    file: "web/src/features/refs/AgentName.test.tsx",
    kind: "role",
    mount: "AgentName, each state the registry reads and each shape",
    title: "the control variant keeps the host control and puts the live link beside it",
  },
  "AgentName mark, not running": {
    constant: "offlineDotBorder",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { pageColor: "page-not-run", prefix: "border-" },
  },
  "AgentName mark, running": {
    constant: "liveDotBg",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { constant: "pageSegmentDoneBg", module: SHELL },
  },
  "AgentName mark, unknown": {
    constant: "unknownDotBorder",
    kind: "colour",
    module: SHELL,
    mount: "AgentName and ClaimChip, with no registry read",
    onPage: { pageColor: "page-not-run", prefix: "border-" },
  },
  "AgentName mark, unresponsive": {
    constant: "stalledDotBorder",
    kind: "colour",
    module: SHELL,
    mount: "AgentName, each state the registry reads and each shape",
    onPage: { pageColor: "page-waiting", prefix: "border-" },
  },
  AgentUnresponsiveNote: {
    constant: "inlineWarningText",
    kind: "colour",
    module: CLASSES,
    mount:
      "AgentName, each state, a session nothing names, and an unresponsive note at a fixed heartbeat",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
  },

  "ApprovalChip no reviews": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-empty",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "ApprovalChip request Cancel": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request Request changes": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "primary" },
    refusedAttr: "aria-disabled",
  },
  "ApprovalChip request backdrop": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title:
      "inside NoTooltips Escape closes the Request changes dialog while its change request is out and leaves the write going",
  },
  "ApprovalChip request dialog": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request heading": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request label": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title: "Request changes requires a reason before it can submit, then posts it",
  },
  "ApprovalChip request reason box": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "ApprovalChip, each state, and the Request changes dialog",
    title:
      "on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only",
  },
  "ApprovalChip request refused": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-request-refused",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "ApprovalChip review": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip review's reason": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews Close": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews backdrop": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews dialog": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews heading": {
    file: "web/src/features/doc/ApprovalChip.test.tsx",
    kind: "role",
    mount: "ApprovalChip, the Reviews dialog",
    title: "clicking the chip opens a popover listing every review",
  },
  "ApprovalChip reviews loading": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-loading",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "ApprovalChip reviews unread": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:approval-reviews-unread",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },

  "ApprovalSteps Approve": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: { constant: "pageInkFill", module: SHELL },
  },
  "ApprovalSteps Not requested": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and a step not requested",
    onPage: [
      { constant: "pageHairBorder", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { constant: "pageMutedText", module: SHELL },
    ],
    property: "draft",
  },
  "ApprovalSteps Request changes": {
    constant: "secondaryButtonDisabledText",
    kind: "colour",
    module: SHELL,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
  },
  "ApprovalSteps chip": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and reasons",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "awaiting",
  },
  "ApprovalSteps entry": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },
  "ApprovalSteps list": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },
  "ApprovalSteps list's host": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "geometry",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    title: "ApprovalSteps at its default layout draws main's list",
  },
  "ApprovalSteps reason": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    title: "a changes-requested step says who sent it back, on which version, and why",
  },
  "ApprovalSteps step name": {
    file: "web/src/features/issue/ApprovalSteps.test.tsx",
    kind: "role",
    mount: "ApprovalSteps, Details' size with versions and reasons",
    title: "lists one named item per entry, in the entries' order, under one Approvals list",
  },

  "AskCard Answer": {
    constant: "splitButtonRefusedAction",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-no-options",
    onPage: { pageColor: "page-quiet", prefix: "refused:text-" },
    refusedAttr: "aria-disabled",
  },
  "AskCard Answer with it anyway": {
    constant: "secondaryButtonDisabledText",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-question-shaped",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "secondary" },
  },
  "AskCard Ask back": {
    also: [
      { constant: "textSecondaryOnSurface", module: SHELL },
      { constant: "menuItemActiveBg", module: CLASSES },
    ],
    constant: "menuItemRefusedText",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-no-options",
    onPage: [
      { constant: "pageInkText", module: SHELL },
      { pageColor: "page-quiet", prefix: "refused:text-" },
    ],
    refusedAttr: "aria-disabled",
  },
  "AskCard Ask back instead": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-question-shaped",
    onPage: { constant: "pageInkFill", module: SHELL },
  },
  "AskCard Cancel, changing an answer": {
    constant: "secondaryButtonDisabledText",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-changing",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
  },
  "AskCard answer box": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "on a phone the empty Request changes reason box and the empty answer box are each two of their lines tall @phone @phone-only",
  },
  "AskCard answer label": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "the answer box stands in place under the options with the split button's action, and Save answer beside Cancel while an answer changes",
  },
  "AskCard approval document": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open approval request, compact",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard approval requested": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open approval request, compact",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard asker": {
    kind: "shot",
    mount: "AskCard, an open blocking question with its session's handles open",
    section: "inbox/page",
  },
  "AskCard asker's name": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "on a phone the Inbox card's copy control is on the label's line above the question's words, the asker's name is drawn whole and the answer box is two lines tall, whoever's turn it is @phone",
  },
  "AskCard block link": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "own:askcard-decision",
    title:
      "an anchored ask draws its quote and its document, and a block ask its Open in document link",
  },
  "AskCard bullet": {
    constant: "pageKindBullet",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    property: "question",
  },
  "AskCard card": {
    constant: "askUrgencyBlockingBorder",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    onPage: { pageColor: "page-failed", prefix: "border-l-" },
  },
  "AskCard compact card": {
    constant: "askUrgencyHighBorder",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open approval request, compact",
    onPage: { pageColor: "page-waiting", prefix: "border-l-" },
  },
  "AskCard compact urgency notch": {
    constant: "badgeHigh",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-compact-record",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
    property: "text",
  },
  "AskCard hand-on badge": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "own:askhandon-nobody",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
  },
  "AskCard hand-on line": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "an open question names whose turn it is only where it is not the reader's, and its menu holds Hand this question to… and Decline to answer",
  },
  "AskCard handed on": {
    file: "web/src/features/inbox/AskCard.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "a hand-on reads the ask's thread again, so a card reading that thread follows the write",
  },
  "AskCard handles line": {
    file: "web/src/__tests__/ask-card.test.tsx",
    kind: "role",
    mount: "AskCard, an open blocking question with its session's handles open",
    title: "AskCard copies its tmux target and confirms success",
  },
  "AskCard kind": {
    constant: "pageKindTag",
    kind: "colour",
    module: CLASSES,
    mount: "AskCard, an open blocking question with its session's handles open",
    property: "question",
  },
  "AskCard question changed": {
    constant: "inlineWarningText",
    kind: "colour",
    module: CLASSES,
    mount: "own:askcard-question-changed",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
  },
  "AskCard reason label": {
    file: "web/src/features/ask-body/AskBody.test.tsx",
    kind: "role",
    mount: "AskCard, an approval a person asked for, with Request changes picked",
    title:
      "an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff",
  },
  "AskCard submit hint": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "AskCard, an approval a person asked for, with Request changes picked",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "AskCard turn": {
    kind: "shot",
    mount: "AskCard, an open blocking question with its session's handles open",
    section: "issue-dashboard/waiting",
  },
  "AskCard turn line": {
    file: "e2e/ask-header-at-width.e2e.ts",
    kind: "geometry",
    mount: "AskCard, an open blocking question with its session's handles open",
    title:
      "the Inbox card's copy control is on the label's line at the end of its first line, whoever's turn it is",
  },
  "AskCard turn, an agent's": {
    file: "web/src/features/doc/ProofDocument.decisions.test.tsx",
    kind: "role",
    mount: "own:askcard-agents-turn",
    title:
      "after Ask back on a decision block, the hosted card's turn label follows the refetched issue asks to the agent's turn",
  },
  "AskCard unsent answer": {
    file: "web/src/features/inbox/AskCard.test.tsx",
    kind: "role",
    mount: "own:askcard-unsent-answer",
    title: "a question closed under the reader keeps their unsent answer, out of the form",
  },
  "AskCard unsent answer note": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-unsent-answer",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "AskCard unsent answer words": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askcard-unsent-answer",
    title:
      "inside NoTooltips an unsent answer draws in the page's colours, and its words break anywhere",
  },
  "AskCard urgency notch": {
    constant: "badgeBlocking",
    kind: "colour",
    module: SHELL,
    mount: "own:askcard-unsent-answer",
    onPage: { constant: "pageFailedText", module: CLASSES },
    property: "text",
  },
  "AskThread unsent reply": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askthread-unsent-reply",
    title:
      "inside NoTooltips an unsent reply draws in the page's colours, and its words break anywhere",
  },
  "AskThread unsent reply note": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "own:askthread-unsent-reply",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "AskThread unsent reply words": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "own:askthread-unsent-reply",
    title:
      "inside NoTooltips an unsent reply draws in the page's colours, and its words break anywhere",
  },

  "AssigneeControl badge, assigned": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    kind: "colour",
    module: CLASSES,
    mount: "AssigneeControl, both variants, assigned and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "AssigneeControl badge, unassigned": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "AssigneeControl, both variants, assigned and not",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
  },
  "AssigneeControl wrapper": {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "AssigneeControl, both variants, assigned and not",
    title: "with touch the floor holds @phone",
  },

  "ClaimChip age": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title: "a claimed issue names its holder and releases the claim from the header",
  },
  "ClaimChip dot": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
  },
  "ClaimChip holder": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title: "the claim shows the holder's live title, not the one stamped on the claim",
  },
  "ClaimChip holder group": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
  },
  "ClaimChip lapsed dot": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title: "a holder the registry no longer lists reads as not running",
  },
  "ClaimChip not running": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title: "a holder the registry no longer lists reads as not running",
  },
  "ClaimChip since group": {
    kind: "shot",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    section: "priorities-in-flight/page",
  },
  "ClaimChip unresponsive": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title:
      "a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free",
  },
  "ClaimChip unresponsive dot": {
    file: "web/src/features/issue/ClaimChip.test.tsx",
    kind: "role",
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    title:
      "a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free",
  },
  "ClaimChip, held": {
    also: [{ constant: "textSecondaryOnSurface", module: SHELL }],
    constant: "surfaceMutedStrongBg",
    kind: "colour",
    module: CLASSES,
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    onPage: [
      { constant: "pageMarkBg", module: CLASSES },
      { constant: "pageInkText", module: SHELL },
    ],
  },
  "ClaimChip, lapsed": {
    also: [{ constant: "textMutedOnSurfaceMuted", module: SHELL }],
    constant: "surfaceMutedBg",
    kind: "colour",
    module: SHELL,
    mount: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    onPage: { constant: "pageLabelChip", module: CLASSES },
  },

  "ConnectionDot connected": {
    constant: "connectionDotConnected",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageSegmentDoneBg", module: SHELL },
  },
  "ConnectionDot connecting": {
    constant: "connectionDotConnecting",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageWaitingBg", module: CLASSES },
  },
  "ConnectionDot failed": {
    constant: "connectionDotFailed",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { pageColor: "page-failed", prefix: "bg-" },
  },
  "ConnectionDot notice": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "ConnectionDot offline": {
    constant: "connectionDotOffline",
    kind: "colour",
    module: CLASSES,
    mount: "ConnectionDot, each state and a pending notice",
    onPage: { pageColor: "page-not-run", prefix: "bg-" },
  },

  "CopyButton copied": {
    constant: "successText",
    kind: "colour",
    module: CLASSES,
    mount: "CopyButton, copied and refused",
    onPage: { constant: "pageStatusDoneText", module: CLASSES },
  },
  "CopyButton failed": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "CopyButton, copied and refused",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "CopyButton failed value": {
    file: "web/src/components/CopyButton.test.tsx",
    kind: "role",
    mount: "own:copybutton-failed-value",
    title: "CopyButton reports a failure when neither clipboard path can copy",
  },
  "CopyButton, icon": {
    kind: "shot",
    mount: "CopyButton, copied and refused",
    section: "issue-dashboard/issue-header",
  },
  "CopyButton, labelled": {
    kind: "shot",
    mount: "CopyButton, copied and refused",
    section: "agents/list",
  },

  "GitHubLink checks": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "GitHubLink link": {
    file: "web/src/features/issue/GitHubLink.test.tsx",
    kind: "role",
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    title: "a pull request whose checks could not be read says so beside its title and state",
  },
  "GitHubLink state": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "GitHubLink, a pull request, a plain link and an unsafe one",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "GitHubLink state, merged": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "own:github-merged",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },

  "IssueComponentsLine chip": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    kind: "colour",
    module: CLASSES,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "IssueComponentsLine inherited from": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "IssueComponentsLine inherited link": {
    file: "web/src/features/issue/IssueComponentsLine.test.tsx",
    kind: "role",
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    title:
      "IssueComponentsLine lists an explicit set as chips, marks retired ids, and links the ancestor it came from",
  },
  "IssueComponentsLine line": {
    file: "web/src/features/issue/IssueComponentsLine.test.tsx",
    kind: "role",
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    title:
      "IssueComponentsLine lists an explicit set as chips, marks retired ids, and links the ancestor it came from",
  },
  "IssueComponentsLine none": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "IssueComponentsLine not attached": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "IssueComponentsLine refusal": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:components-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "IssueComponentsLine retired chip": {
    also: [{ constant: "badgeHigh", module: CLASSES, property: "text" }],
    constant: "badgeHigh",
    kind: "colour",
    module: CLASSES,
    mount: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "bg",
  },

  "IssueLabels chip": {
    kind: "shot",
    mount: "IssueLabels, its chips and its picker open",
    section: "issue-dashboard/issue-header",
  },
  "IssueLabels line": {
    file: "e2e/labels.e2e.ts",
    kind: "geometry",
    mount: "IssueLabels, its chips and its picker open",
    title:
      "twelve thirty-character labels wrap in the header, ten then +2, without widening the page",
  },
  "IssueLabels rail line": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "IssueLabels, with no labels, and saving",
    title: "inside NoTooltips the empty labels control says Add a label",
  },
  "IssueLabels trigger": {
    constant: "secondaryButtonDisabledText",
    kind: "colour",
    module: SHELL,
    mount: "IssueLabels, with no labels, and saving",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
      { pageColor: "page-quiet", prefix: "refused:text-" },
    ],
    refusedAttr: "aria-disabled",
  },

  "IssuePriorityLine chip": {
    also: [{ constant: "badgePrimary", module: CLASSES, property: "text" }],
    constant: "badgePrimary",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
    property: "bg",
  },
  "IssuePriorityLine inherited chip": {
    also: [{ constant: "borderStrong", module: SHELL }],
    constant: "textMutedOnCanvas",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
  },
  "IssuePriorityLine line": {
    file: "web/src/features/priorities/IssuePriorityLine.test.tsx",
    kind: "geometry",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    title: "on a phone the trigger follows the chips' group, whose last entry is a chip or a +N",
  },
  "IssuePriorityLine link": {
    file: "web/src/features/priorities/IssuePriorityLine.test.tsx",
    kind: "role",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    title:
      "the line names the priority an issue advances, by its order and title, and links to its page",
  },
  "IssuePriorityLine not saved": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:priority-line-not-saved",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "IssuePriorityLine priorities unread": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "IssuePriorityLine, at the cap, with its priorities unread",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "IssuePriorityLine trigger": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "geometry",
    mount: "IssuePriorityLine, its own priority and an inherited one",
    title: "the priorities' trigger has the height of its siblings in Details",
  },
  "IssuePriorityLine trigger square": {
    constant: "secondaryButtonGroupDisabledText",
    kind: "colour",
    module: CLASSES,
    mount: "IssuePriorityLine, its own priority and an inherited one",
  },

  "LabelPill, selected": {
    also: [{ constant: "textSecondaryOnSurface", module: SHELL }],
    constant: "surfaceMutedStrongBg",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: [
      { constant: "pageMarkBg", module: CLASSES },
      { constant: "pageInkText", module: SHELL },
    ],
  },
  Pill: {
    also: [{ constant: "textMutedOnSurfaceMuted", module: SHELL }],
    constant: "surfaceMutedBg",
    kind: "colour",
    module: SHELL,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { constant: "pageLabelChip", module: CLASSES },
  },
  StatusPill: {
    also: [{ constant: "statusPill", module: CLASSES, property: "text" }],
    constant: "statusPill",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "StatusPill dot": {
    constant: "statusPillDot",
    kind: "colour",
    module: CLASSES,
    mount: "Pill, LabelPill and StatusPill",
    onPage: { pageColor: "page-quiet", prefix: "bg-" },
  },

  "MultiSelect checkbox": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect clear": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect clear's host": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "geometry",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title:
      "the arrows scroll a multi-select's list the least that shows the option they mark active whole above its Clear foot",
  },
  "MultiSelect empty": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with nothing to pick",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "MultiSelect option detail": {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageMutedText", module: SHELL },
  },
  "MultiSelect option label": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title:
      "optionLabel renders the row text and the search matches it while the value stays the key",
  },
  "MultiSelect panel": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title:
      "the trigger names the open list's panel, the host's marks are on the trigger and the text box, and focusOnOpen false leaves the focus",
  },
  "MultiSelect refusal": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "MultiSelect row": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title: "clicking rows toggles a multi-selection, the trigger counts it and Clear empties it",
  },
  "MultiSelect row, active": {
    also: [{ constant: "selectedCardBorder", module: CLASSES }],
    constant: "selectedCardBg",
    kind: "colour",
    module: CLASSES,
    mount: "MultiSelect, open with a pick, details and a refusal",
    onPage: { constant: "pageMarkBg", module: CLASSES },
  },
  "MultiSelect search": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "role",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title: "the search narrows the rows and arrows, Enter and Escape drive them from the input",
  },
  "MultiSelect search's host": {
    file: "web/src/components/MultiSelect.test.tsx",
    kind: "geometry",
    mount: "MultiSelect, open with a pick, details and a refusal",
    title:
      "ArrowDown and ArrowUp scroll the list the least that shows the option they mark active whole below its text box, and scroll nothing else",
  },
  "MultiSelect trigger": {
    kind: "shot",
    mount: "MultiSelect, open with a pick, details and a refusal",
    section: "agents/filters",
  },

  "PinButton, pinned": {
    constant: "primaryButtonBg",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: { constant: "pageInkFill", module: SHELL },
  },
  "PinButton, quiet": {
    constant: "textMutedHoverToSecondary",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: { constant: "pageQuietText", module: SHELL },
  },
  "PinButton, unpinned": {
    also: [{ constant: "secondaryButtonText", module: SHELL }],
    constant: "secondaryButtonBorder",
    kind: "colour",
    module: SHELL,
    mount: "PinButton, pinned, unpinned and quiet",
    onPage: [
      { constant: "pageLineBorder", module: SHELL },
      { constant: "pageMutedText", module: SHELL },
    ],
  },

  "PriorityControl badge, P0": {
    also: [{ constant: "badgeBlocking", module: SHELL, property: "text" }],
    constant: "badgeBlocking",
    kind: "colour",
    module: SHELL,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "PriorityControl badge, P1": {
    also: [{ constant: "badgeHigh", module: CLASSES, property: "text" }],
    constant: "badgeHigh",
    kind: "colour",
    module: CLASSES,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "PriorityControl badge, none": {
    also: [{ constant: "badgeLow", module: CLASSES, property: "text" }],
    constant: "badgeLow",
    kind: "colour",
    module: CLASSES,
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    onPage: [
      { constant: "pagePaneBg", module: CLASSES },
      { constant: "pageQuietText", module: SHELL },
    ],
    property: "bg",
  },
  "PriorityControl wrapper": {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "PriorityControl and PriorityEditor, both variants, set and not",
    title: "with touch the floor holds @phone",
  },

  "ProofDocument Next open decision": {
    file: "e2e/ask-blocks.e2e.ts",
    kind: "role",
    mount: "ProofDocument, two open decisions and a block's references",
    title: "open decision navigation cycles through the available decisions",
  },
  "ProofDocument Rebuild": {
    file: "web/src/features/issue-page/shared-controls.options.test.tsx",
    kind: "role",
    mount: "ProofDocument, a history that cannot load",
    title: "inside NoTooltips Rebuild keeps its focus until the rebuilt document is read",
  },
  "ProofDocument block references": {
    also: [{ constant: "badgeMed", module: CLASSES, property: "text" }],
    constant: "badgeMed",
    kind: "colour",
    module: CLASSES,
    mount: "ProofDocument, two open decisions and a block's references",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "ProofDocument load failure": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-load-failure",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "ProofDocument open decision link": {
    kind: "shot",
    mount: "ProofDocument, two open decisions and a block's references",
    section: "issue-spec/decisions",
  },
  "ProofDocument open decisions": {
    also: [{ constant: "badgeMed", module: CLASSES, property: "text" }],
    constant: "badgeMed",
    kind: "colour",
    module: CLASSES,
    mount: "ProofDocument, two open decisions and a block's references",
    onPage: { constant: "pageLabelChip", module: CLASSES },
    property: "bg",
  },
  "ProofDocument open decisions navigator": {
    kind: "shot",
    mount: "ProofDocument, two open decisions and a block's references",
    section: "issue-spec/decisions",
  },
  "ProofDocument read line": {
    file: "web/src/features/doc/ProofDocument.spec-marks.test.tsx",
    kind: "role",
    mount: "own:proofdoc-read-line",
    title:
      "the Spec tab marks stale and changed blocks through the editor, names the changed sections, then records the version it shows",
  },
  "ProofDocument rebuild failure": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-rebuild-failure",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "ProofDocument rebuild refusal": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "ProofDocument, a history that cannot load",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "ProofDocument repair refusal": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:proofdoc-repair-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },

  "RefusableButton primary": {
    also: [{ constant: "primaryButtonDisabled", module: CLASSES }],
    constant: "primaryButtonBg",
    kind: "colour",
    module: SHELL,
    mount: "RefusableButton, primary refused and compact secondary",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "primary" },
    refusedAttr: "aria-disabled",
  },
  "RefusableButton secondary-compact": {
    constant: "secondaryButtonDisabledText",
    kind: "colour",
    module: SHELL,
    mount: "RefusableButton, primary refused and compact secondary",
    onPage: { constant: "PAGE_LOOKS", module: REFUSABLE, property: "secondary-compact" },
  },

  "RepoControl box, inherited": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title:
      "RepoControl lists the project's default repository, shows the resolved one, and patches repo",
  },
  "RepoControl box, its own": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title:
      "RepoControl lists the project's default repository, shows the resolved one, and patches repo",
  },
  "RepoControl clear": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title: "RepoControl sends null for Inherit",
  },
  "RepoControl description": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "role",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title: "RepoControl describes the %s repository",
  },
  "RepoControl line": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "geometry",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title:
      "RepoControl's line wraps, and the server's refusal is an item of its own beside a badge that narrows to the line",
  },
  "RepoControl refusal": {
    constant: "dangerText",
    kind: "colour",
    module: SHELL,
    mount: "own:repo-refusal",
    onPage: { constant: "pageFailedText", module: CLASSES },
  },
  "RepoControl wrapper": {
    file: "web/src/features/issue/RepoControl.test.tsx",
    kind: "geometry",
    mount:
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    title:
      "RepoControl's line wraps, and the server's refusal is an item of its own beside a badge that narrows to the line",
  },

  RouteReachUnknownMarker: {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
  },
  UnreachableRouteMarker: {
    also: [
      { constant: "calloutWarningBg", module: SHELL },
      { constant: "calloutWarningText", module: SHELL },
    ],
    constant: "calloutWarningBorder",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
  },
  UnresponsiveRouteMarker: {
    constant: "textMutedOnSurface",
    kind: "colour",
    module: SHELL,
    mount: "RouteReach, each marker",
    onPage: { constant: "pageStateText", module: CLASSES, property: "waiting" },
  },

  "SubscribedAgents heading": {
    file: "web/src/features/issue/IssuePage.test.tsx",
    kind: "role",
    mount: "SubscribedAgents, one removable and one subscribed more widely",
    title: "IssuePage hides the Subscribed agents header when there are no subscribers",
  },

  "approvalPillClassName approved": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: [
      { constant: "pageStatusDoneText", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { pageColor: "page-passed", prefix: "border-" },
    ],
    property: "approved",
  },
  "approvalPillClassName awaiting": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "awaiting",
  },
  "approvalPillClassName changes_requested": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, the Reviews dialog",
    onPage: [
      { constant: "pageFailedText", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { pageColor: "page-failed", prefix: "border-" },
    ],
    property: "changes_requested",
  },
  "approvalPillClassName draft": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalSteps, Details' size with versions and a step not requested",
    onPage: [
      { constant: "pageHairBorder", module: CLASSES },
      { constant: "pagePaperBg", module: CLASSES },
      { constant: "pageMutedText", module: SHELL },
    ],
    property: "draft",
  },
  "approvalPillClassName stale": {
    constant: "approvalPill",
    kind: "colour",
    module: CLASSES,
    mount: "ApprovalChip, each state, and the Request changes dialog",
    onPage: { constant: "pageWaitingChip", module: CLASSES },
    property: "stale",
  },
  badgeSelectWrapper: {
    file: "e2e/control-floor.e2e.ts",
    kind: "geometry",
    mount: "AssigneeControl, both variants, assigned and not",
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
