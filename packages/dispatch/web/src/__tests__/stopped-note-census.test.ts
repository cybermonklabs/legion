// biome-ignore-all lint/suspicious/noTemplateCurlyInString: The table quotes TypeScript source, including template placeholders.

import { test } from "bun:test";
import { join } from "node:path";
import * as ts from "typescript";
import { calleeName, type Mod, readProgram, text, where } from "./composer-census/program";
import { testTitles } from "./composer-census/test-titles";

const root = join(import.meta.dir, "..");
const storeFiles: Readonly<Record<string, true>> = {
  "features/writes/keyed-write.ts": true,
  "features/writes/write-store.ts": true,
  "features/writes/write-storage.ts": true,
  "features/writes/PendingWritesIndicator.tsx": true,
};
const notes: Readonly<Record<string, true>> = { stoppedWriteNote: true, stoppedNote: true };
const errors: Readonly<Record<string, true>> = {
  SendStoppedError: true,
  SendExpiredError: true,
  SendMovedError: true,
};

interface Holder {
  readonly module: string;
  readonly test: string;
  readonly titles: readonly [string, string, ...string[]];
  readonly listeners?: readonly ("writes.subscribe" | "useHeldStops" | "useHeldOfferState")[];
}

type Kind = "hook-render" | "store-row" | "not-shown" | "held";
type Group = readonly [fn: string, kind: Kind, sites: readonly string[], detail?: string];

const offerTitles = [
  "a stopped write stays kept and Discard in Pending changes ends the offer's stopped note",
  "a stopped write stays kept and a Retry in Pending changes ends the offer's stopped note before its answer arrives",
] as const;

const holders: Readonly<Record<string, Holder>> = {
  stopTurn: {
    module: "features/agent-view/AgentConversationPage.tsx",
    test: "features/agent-view/AgentConversationPage.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the live view's stop note",
      "a stopped write stays kept and a Retry in Pending changes ends the live view's stop note before its answer arrives",
    ],
  },
  dismiss: {
    module: "features/inbox/useInboxDismiss.ts",
    test: "features/inbox/dismiss.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the Inbox's dismissal note",
      "a stopped write stays kept and a Retry in Pending changes ends the Inbox's dismissal note before its answer arrives",
    ],
  },
  snooze: {
    module: "features/inbox/useInboxSelection.ts",
    test: "features/inbox/useAskSnooze.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the bulk snooze note",
      "a stopped write stays kept and a Retry in Pending changes ends the bulk snooze note before its answer arrives",
      "a stopped write stays kept and Discard of one of three stopped snoozes in Pending changes counts two",
    ],
  },
  askWrites: {
    module: "features/inbox/ask-writes.ts",
    test: "features/inbox/useAskSnooze.test.tsx",
    titles: [
      "Retry in Pending changes clears the row snooze's stopped note",
      "Discard in Pending changes clears the row snooze's stopped note",
    ],
  },
  compose: {
    module: "features/inbox/ComposeDialog.tsx",
    test: "features/inbox/ComposeDialog.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the compose dialog's note",
      "a stopped write stays kept and a Retry in Pending changes ends the compose dialog's note before its answer arrives",
    ],
  },
  picker: {
    module: "features/issue/useIssueFieldWrite.ts",
    test: "features/issue/useIssueFieldWrite.test.tsx",
    listeners: ["writes.subscribe"],
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the picker's stopped note and Retry",
      "a stopped write stays kept and a Retry in Pending changes ends the picker's stopped note before its answer arrives",
    ],
  },
  board: {
    module: "features/project/board-moves.ts",
    test: "features/project/IssueBoard.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the board's move note",
      "a stopped write stays kept and a Retry in Pending changes ends the board's move note before its answer arrives",
    ],
  },
  table: {
    module: "features/project/issues-table-recovery.ts",
    test: "features/project/IssuesTable.test.tsx",
    listeners: ["writes.subscribe"],
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the table's note of it",
      "a stopped write stays kept and a Retry in Pending changes ends the table's note of it before its answer arrives",
    ],
  },
  daemons: {
    module: "features/settings/LegionDaemonsSection.tsx",
    test: "features/settings/LegionDaemonsSection.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the daemon section's note",
      "a stopped write stays kept and a Retry in Pending changes ends the daemon section's note before its answer arrives",
    ],
  },
  projects: {
    module: "features/settings/ProjectsSection.tsx",
    test: "features/settings/ProjectsSection.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes ends the project setting's note",
      "a stopped write stays kept and a Retry in Pending changes ends the project setting's note before its answer arrives",
    ],
  },
  parentStatus: {
    module: "features/issue/parent-status/useParentStatusMove.ts",
    test: "features/issue/parent-status/useParentStatusMove.test.tsx",
    titles: [
      "a stopped write stays kept and Discard in Pending changes closes the parent status dialog",
      "a stopped write stays kept and a Retry in Pending changes closes the parent status dialog before its answer arrives",
    ],
  },
  newIssueOffer: {
    module: "features/search/NewIssueOffer.tsx",
    test: "features/search/NewIssueOffer.test.tsx",
    titles: offerTitles,
  },
  sendToAgentOffer: {
    module: "features/search/SendToAgentOffer.tsx",
    test: "features/search/SendToAgentOffer.test.tsx",
    // The shared offer hook calls stillShown itself.
    listeners: ["useHeldStops", "useHeldOfferState"],
    titles: offerTitles,
  },
};

// A repeated expression lists each occurrence, even when its function and text are identical.
const entries: Readonly<Record<string, readonly Group[]>> = {
  "app.tsx": [
    [
      "signOutFailure",
      "hook-render",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote("the sign-out", "made", { anew: "Every change is still here. Retry ends your session, or finds it ended, and signs you out here.", })',
      ],
    ],
  ],
  "features/agent-view/AgentConversationPage.tsx": [
    [
      "AgentConversationPage",
      "hook-render",
      [
        "switchRefusal instanceof SendStoppedError",
        'stoppedWriteNote("the switch", "sent", { anew: "Picking a model or thinking level again sends a new switch.", })',
      ],
    ],
    [
      "onStop",
      "held",
      [
        "stoppedWriteNote( what, made, error instanceof SendStoppedError ? { anew, stopped: error } : { anew } )",
        "error instanceof SendStoppedError",
      ],
      "stopTurn",
    ],
  ],
  "features/agents/BroadcastSends.tsx": [
    [
      "endedReason",
      "store-row",
      ["error instanceof SendExpiredError", "error instanceof SendStoppedError"],
    ],
    ["BroadcastSends", "store-row", ["row.error instanceof SendStoppedError"]],
  ],
  "features/artifacts/ArtifactUpload.tsx": [
    [
      "DraftUploadStatus",
      "hook-render",
      ["stoppedNote(upload, STOPPED_UPLOAD_WORDS.what, STOPPED_UPLOAD_WORDS.made)"],
    ],
    [
      "ArtifactUploadStatus",
      "hook-render",
      [
        'stoppedWriteNote( "the upload", "stored", staged ? { again: "Upload", method: upload.method, stopped: upload.error } : { anew: "Uploading the file again is a new upload, which Dispatch may store a second time.", } )',
      ],
    ],
  ],
  "features/artifacts/CreateDocument.tsx": [
    [
      "stoppedCreate",
      "hook-render",
      [
        'stoppedWriteNote(`the document “${title}”`, "made", { anew: "Press Create again: if it was, Dispatch says that title is taken and the list shows the document.", })',
      ],
    ],
    ["useDocumentCreate", "hook-render", ["create.error instanceof SendStoppedError"]],
  ],
  "features/artifacts/DocumentWayBack.tsx": [
    [
      "stoppedCorrection",
      "hook-render",
      [
        'stoppedWriteNote(`the title “${title}”`, "saved", { anew: "The heading reads the title again from Dispatch: where it does not show this one, Save sends it again as a new correction.", })',
      ],
    ],
    [
      "onError",
      "not-shown",
      ["error instanceof SendStoppedError"],
      "Only refreshes the artifact; the note reads the hook at render.",
    ],
    ["CorrectTitle", "hook-render", ["rename.error instanceof SendStoppedError"]],
    [
      "RemoveDocument",
      "hook-render",
      [
        'stoppedWriteNote(`the delete of “${(remove.variables ?? artifact).name}”`, "made", { again: "Delete", method: remove.method, stopped: remove.error, })',
      ],
    ],
    [
      "RestoreDocument",
      "hook-render",
      [
        'stoppedWriteNote(`the restore of “${(restore.variables ?? artifact).name}”`, "made", { again: "Restore", method: restore.method, stopped: restore.error, })',
      ],
    ],
  ],
  "features/ask-body/AskBody.tsx": [
    [
      "AskBody",
      "hook-render",
      [
        "mutation.error instanceof SendStoppedError",
        "stoppedWriteNote( ASK_FORM_WORDS.stopped.answer, ASK_FORM_WORDS.stopped.answer_done, { anew: ASK_FORM_WORDS.stopped.closed, stopped: mutation.error, } )",
      ],
    ],
    [
      "AskBody",
      "store-row",
      [
        "stoppedWriteNote( ASK_FORM_WORDS.stopped.answer, ASK_FORM_WORDS.stopped.answer_done, { anew: ASK_FORM_WORDS.stopped.closed, stopped: mutation.kept.refusal, } )",
      ],
    ],
  ],
  "features/ask-body/DeclineControl.tsx": [
    [
      "declineRefusal",
      "hook-render",
      [
        "error instanceof SendStoppedError",
        "stoppedWriteNote(ASK_DECLINE_WORDS.stopped.what, ASK_DECLINE_WORDS.stopped.done, { anew: ASK_DECLINE_WORDS.again, })",
      ],
    ],
  ],
  "features/conversation/KeptDraftOffers.tsx": [
    ["KeptReplyOffer", "store-row", ["refused?.refusal instanceof SendStoppedError"]],
  ],
  "features/conversation/MentionComposer.tsx": [
    [
      "refusalMessage",
      "store-row",
      [
        "refusal instanceof SendStoppedError",
        "refusal instanceof SendMovedError",
        "stoppedWriteNote(words.what, words.made, { method: sendMethod(request), stopped: refusal, })",
        "refusal instanceof SendMovedError",
      ],
    ],
    [
      "outlineRefusalMessage",
      "store-row",
      [
        "refusal instanceof SendMovedError",
        "refusal instanceof SendExpiredError",
        "refusal instanceof SendStoppedError",
      ],
    ],
    [
      "outlineUploadRefusal",
      "hook-render",
      ["stoppedNote(upload, COMPOSER_WORDS.stoppedUpload.what, COMPOSER_WORDS.stoppedUpload.made)"],
    ],
  ],
  "features/conversation/PendingSendTurn.tsx": [
    ["PendingSendStatus", "store-row", ["held.refusal instanceof SendStoppedError"]],
  ],
  "features/conversation/composer-send-reason.ts": [
    ["composerDiscardLabel", "not-shown", ["refusal instanceof SendStoppedError"]],
  ],
  "features/conversation/held-sends.ts": [
    ["carriedTo", "not-shown", ["refusal instanceof SendStoppedError"]],
  ],
  "features/conversation/send-request.ts": [
    [
      "movedSendNote",
      "store-row",
      [
        'stoppedWriteNote(`${what(kind.noun)}${addressWords(stopped, "to")}`, made(kind.made), { anew, })',
      ],
    ],
    ["sameAddressSendNote", "store-row", ["refusal instanceof SendExpiredError"]],
  ],
  "features/credentials/CredentialDecisionButtons.tsx": [
    [
      "CredentialDecisionButtons",
      "hook-render",
      [
        "approve.error instanceof SendStoppedError",
        'stoppedWriteNote("the approval", "made", { anew: "Pressing Approve again sends a new approval.", })',
        "deny.error instanceof SendStoppedError",
        'stoppedWriteNote("the denial", "made", { anew: "Pressing Deny again sends a new denial.", })',
      ],
    ],
  ],
  "features/credentials/CredentialRequestsSection.tsx": [
    [
      "ExpiredRowLines",
      "hook-render",
      [
        "dismiss.error instanceof SendStoppedError",
        'stoppedWriteNote("the dismissal of this request", "made", { anew: "Pressing Dismiss again sends a new dismissal.", })',
      ],
    ],
  ],
  "features/credentials/MachineLoginPage.tsx": [
    [
      "MachineLoginPage",
      "hook-render",
      [
        "lookup.error instanceof SendStoppedError",
        'stoppedWriteNote("the lookup of that code", "made", { anew: "Look up sends the code in the field as a new lookup.", })',
      ],
    ],
  ],
  "features/credentials/RevocableList.tsx": [
    [
      "RevocableList",
      "hook-render",
      [
        "mutation.error instanceof SendStoppedError",
        'stoppedWriteNote(`the revoke of ${rowName(refused)}`, "made", { anew: "Pressing Revoke again sends a new revoke.", })',
      ],
    ],
  ],
  "features/decision-card/DecisionCard.tsx": [
    [
      "DecisionActs",
      "hook-render",
      [
        "keep.error instanceof SendStoppedError",
        "stoppedWriteNote( `${stopped.keep.before}${name}${stopped.keep.after}`, stopped.keep_done, { anew: stopped.keep_anew } )",
      ],
    ],
    [
      "DecisionActs",
      "store-row",
      [
        "stoppedWriteNote(stopped.change, stopped.change_done, { anew: stopped.change_anew, stopped: change.kept.refusal, })",
      ],
    ],
    [
      "ChangeForm",
      "hook-render",
      [
        "change.error instanceof SendStoppedError",
        "stoppedWriteNote(stopped.change, stopped.change_done, { anew: stopped.change_anew, stopped: change.error, })",
      ],
    ],
  ],
  "features/delivery/DeliverySettingsForm.tsx": [
    [
      "DeliverySettingsFields",
      "hook-render",
      [
        "save.error instanceof SendStoppedError",
        'stoppedWriteNote("the delivery settings", "saved", { anew: "Save delivery settings sends what the form holds now.", })',
      ],
    ],
  ],
  "features/delivery/SessionGroupsEditor.tsx": [
    [
      "SessionGroupsEditor",
      "hook-render",
      [
        "save.error instanceof SendStoppedError",
        'stoppedWriteNote(refused.what, "saved", { anew: "Making it again sends it as a new write.", })',
      ],
    ],
  ],
  "features/doc/ApprovalChip.tsx": [
    [
      "RequestChangesDialog",
      "hook-render",
      [
        "error instanceof SendStoppedError",
        "stoppedWriteNote(REVIEW_WORDS.what, REVIEW_WORDS.made, { anew: REVIEW_WORDS.request_changes_anew, stopped: error, })",
      ],
    ],
    ["reviewNotice", "hook-render", ["stoppedNote(review, REVIEW_WORDS.what, REVIEW_WORDS.made)"]],
  ],
  "features/doc/NameVersionDialog.tsx": [
    [
      "NameVersionDialog",
      "hook-render",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote("the new version", "made", { anew: "Saving it again names a new version.", })',
      ],
    ],
  ],
  "features/doc/ProofDocument.tsx": [
    [
      "ProofDocument",
      "hook-render",
      [
        "rebuild.error instanceof SendStoppedError",
        'stoppedWriteNote(`the rebuild of ${artifact.name}`, "made", { anew: "Rebuilding again sends a new rebuild.", })',
      ],
    ],
  ],
  "features/document/DocumentPage.tsx": [
    [
      "DocumentSubscribers",
      "hook-render",
      [
        'stoppedNote( unsubscribe, `this agent\'s unsubscribe from “${(unsubscribe.variables ?? artifact).name}”`, "made" )',
      ],
    ],
  ],
  "features/inbox/ApprovalRequestReview.tsx": [
    [
      "ApprovalRequestReview",
      "hook-render",
      ["stoppedNote(approve, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made)"],
    ],
  ],
  "features/inbox/AskRecipients.tsx": [
    [
      "AskRecipients",
      "hook-render",
      [
        'stoppedNote(unfollow, "the unfollow", "made")',
        'stoppedNote(unsubscribe, "the unsubscribe", "made")',
      ],
    ],
  ],
  "features/inbox/AskThread.tsx": [
    ["replyRefusal", "hook-render", ["stoppedNote(reply, REPLY_WORDS.what, REPLY_WORDS.made)"]],
  ],
  "features/inbox/ComposeDialog.tsx": [
    [
      "refusalWords",
      "held",
      [
        "refusal instanceof SendStoppedError",
        "stoppedWriteNote(what, made, { method, stopped: refusal })",
      ],
      "compose",
    ],
  ],
  "features/inbox/ThreadRowCard.tsx": [
    [
      "ThreadRowCard",
      "hook-render",
      ['stoppedNote(markRead, "this thread\'s read mark", "saved")'],
    ],
  ],
  "features/inbox/answer-failure.ts": [
    ["answerFailure", "hook-render", ['stoppedNote(answer, "your answer", "saved")']],
    [
      "clarificationFailure",
      "hook-render",
      [
        "stoppedNote( clarification, ASK_FORM_WORDS.stopped.clarification, ASK_FORM_WORDS.stopped.clarification_done )",
      ],
    ],
  ],
  "features/inbox/ask-writes.ts": [
    [
      "<module>",
      "not-shown",
      ["outcome.refusal instanceof SendStoppedError"],
      "Keeps a stopped Retry out of the hold of Dispatch's refusals; the kept note reads the store's row.",
    ],
  ],
  "features/inbox/mark-all.ts": [
    [
      "<module>",
      "hook-render",
      [
        'stoppedWriteNote("the read mark", "saved", { anew: "The Inbox is read again from Dispatch, and Mark all read sends a new mark for any thread still unread.", })',
      ],
    ],
    [
      "onError",
      "not-shown",
      ["error instanceof SendStoppedError"],
      "Only reads the Inbox again; no text is saved.",
    ],
    ["useMarkAllRead", "hook-render", ["write.error instanceof SendStoppedError"]],
  ],
  "features/inbox/outstanding-answers.ts": [
    ["of", "held", ["failure instanceof SendStoppedError"], "askWrites"],
  ],
  "features/inbox/useAskHandOn.ts": [
    [
      "useAskHandOn",
      "hook-render",
      ["stoppedNote(mutation, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made)"],
    ],
    [
      "of",
      "held",
      [
        "stoppedNote( { error: entry.failure, method: HAND_ON_METHOD }, HAND_ON_STOPPED_WORDS.what, HAND_ON_STOPPED_WORDS.made )",
      ],
      "askWrites",
    ],
  ],
  "features/inbox/useAskSnooze.tsx": [
    [
      "of",
      "held",
      [
        "stoppedNote( { error: entry.failure, method: snoozeMethod(entry.press) }, entry.press.until === null ? SNOOZE_STOPPED_WORDS.unsnooze : SNOOZE_STOPPED_WORDS.snooze, SNOOZE_STOPPED_WORDS.made )",
      ],
      "askWrites",
    ],
    ["submit", "held", ["reason instanceof SendStoppedError"], "snooze"],
  ],
  "features/inbox/useInboxDismiss.ts": [
    [
      "dismissStoppedText",
      "held",
      [
        "stoppedWriteNote(dismissWhat(input), DISMISS_MADE, { anew: input.restore === true ? `Moving ${them} back again sends a new write.` : `Dismissing ${them} again sends a new write.`, stopped, })",
      ],
      "dismiss",
    ],
    ["onError", "held", ["error instanceof SendStoppedError"], "dismiss"],
  ],
  "features/inbox/useInboxSelection.ts": [
    [
      "snoozeStoppedText",
      "held",
      [
        'stoppedWriteNote(`the snooze of ${stopped} of ${of}`, "saved", { anew: stopped === 1 ? "It stays marked, and the next pick snoozes it as a new write." : "They stay marked, and the next pick snoozes them as a new write.", })',
      ],
      "snooze",
    ],
  ],
  "features/issue/CreateIssueDialog.tsx": [
    ["CreateIssueDialog", "hook-render", ['stoppedNote(mutation, "the new issue", "made")']],
  ],
  "features/issue/IssueHeader.tsx": [
    [
      "IssueHeader",
      "hook-render",
      [
        "updateIssue.error instanceof SendStoppedError",
        'stoppedWriteNote("the new parent", "saved", { anew: "Saving it again sends it as a new write.", })',
        'stoppedNote(updateState, "the pin status", "saved")',
        'stoppedNote(unsubscribe, "this agent\'s unsubscribe", "made")',
        'stoppedNote(releaseClaim, "the release of this claim", "made")',
        "updateIssue.error instanceof SendStoppedError",
        'stoppedWriteNote("this change to the issue", "saved", { anew: "Retry sends what the field holds now as a new write.", })',
      ],
    ],
  ],
  "features/issue/parent-status/useParentStatusMove.ts": [
    [
      "writeRefusal",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote("this status change", "made", { anew: "The page reads the issues again.", })',
      ],
      "parentStatus",
    ],
  ],
  "features/issue/useIssueComponents.ts": [
    [
      "useIssueComponents",
      "hook-render",
      [
        "mutation.error instanceof SendStoppedError",
        'stoppedWriteNote(`the components of ${issue.key}`, "saved", { anew: "They are read again from Dispatch, and saving them again sends a new write.", })',
        "mutation.error instanceof SendStoppedError",
      ],
    ],
  ],
  "features/issue/useIssueFieldWrite.ts": [
    [
      "stoppedPickNote",
      "held",
      [
        'stoppedWriteNote(what, "saved", { method: refused.method, stopped })',
        'stoppedWriteNote(what, "saved", { anew: "The newer change shown goes to Dispatch after it, so that one is stored last.", })',
      ],
      "picker",
    ],
    [
      "useIssueFieldWrite",
      "held",
      [
        "previous.refusal instanceof SendStoppedError",
        "shownRefusal.refusal instanceof SendStoppedError",
      ],
      "picker",
    ],
    ["join", "held", ["row.refusal instanceof SendStoppedError"], "picker"],
    ["make", "held", ["again.refusal instanceof SendStoppedError"], "picker"],
    ["note", "held", ["current.refusal instanceof SendStoppedError"], "picker"],
  ],
  "features/issue-page/DecisionActions.tsx": [
    ["ChangeComposer", "hook-render", ["error instanceof SendStoppedError"]],
  ],
  "features/issue-page/IssueClaimControl.tsx": [
    [
      "IssueClaimControl",
      "hook-render",
      ['stoppedNote(failure, "the release of this claim", "made")'],
    ],
  ],
  "features/issue-page/IssueHeader.tsx": [
    [
      "IssueHeader",
      "hook-render",
      [
        'stoppedNote(writes.pin, "the pin status", "saved")',
        "updateIssue.error instanceof SendStoppedError",
        'stoppedWriteNote("this change to the issue", "saved", { anew: "Retry sends what the field holds now as a new write.", })',
      ],
    ],
  ],
  "features/issue-page/IssueMargin.tsx": [
    [
      "closedStoppedNote",
      "hook-render",
      [
        'stoppedWriteNote(what, "saved", { anew: `The issue is closed, so the ${field} cannot be saved again.`, })',
      ],
    ],
    [
      "IssueMarginPanel",
      "hook-render",
      [
        "fieldFailure?.error instanceof SendStoppedError",
        'stoppedWriteNote("this change to the issue", "saved", { anew: "Retry sends what the field holds now as a new write.", })',
      ],
      "useSaidFailure drops its copy on the originating hook reset.",
    ],
    ["IssueMarginPanel", "hook-render", ["writes.updateIssue.error instanceof SendStoppedError"]],
  ],
  "features/issue-page/useIssueBlockedBy.ts": [
    [
      "useIssueBlockedBy",
      "hook-render",
      [
        "write.error instanceof SendStoppedError",
        'stoppedWriteNote(`what ${issueKey} waits on`, "saved", { anew: "Saving again sends what the box holds now as a new write.", })',
      ],
    ],
  ],
  "features/issue-page/useIssueHeaderWrites.ts": [
    [
      "useIssueHeaderWrites",
      "hook-render",
      [
        "updateIssue.error instanceof SendStoppedError",
        'stoppedWriteNote("the new parent", "saved", { anew: "Saving it again sends it as a new write.", })',
      ],
    ],
  ],
  "features/margin/margin-context.tsx": [
    ["giveWay", "not-shown", ["refused.refusal instanceof SendStoppedError"]],
  ],
  "features/margin/useCommentActionQueue.ts": [
    ["actionFailure", "hook-render", ['stoppedNote(action, "this action", "saved")']],
  ],
  "features/priorities/IssuePriorityLine.tsx": [
    [
      "IssuePriorityLine",
      "hook-render",
      [
        'stoppedWriteNote("what this issue advances", "saved", { anew: "It is read again, and adding or removing a priority sends a new write.", })',
      ],
    ],
  ],
  "features/project/board-moves.ts": [
    [
      "moveFailure",
      "held",
      [
        "cause instanceof SendStoppedError",
        'stoppedWriteNote(`the move of ${key}`, "made", { anew: "The board is read again from Dispatch, and moving the card again sends a new move.", })',
      ],
      "board",
    ],
  ],
  "features/project/issues-table-actions.ts": [
    [
      "apply",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote(what, "saved", { method: "PATCH", stopped: first.error })',
      ],
      "table",
    ],
    [
      "moveIntoWork",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote(what, "made", { method: "POST", stopped: error })',
        'stoppedWriteNote(what, "made", { anew: `Finish the interrupted action: it checks ${epic} again and asks before it moves it.`, })',
      ],
      "table",
    ],
    [
      "runQueued",
      "not-shown",
      ["error.cause instanceof SendStoppedError"],
      "Only omits the uncertain issue from the list of issues not moved; the note is tracked by recovery.",
    ],
    [
      "newEpic",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote(`the epic “${title}”`, "made", { method: "POST", stopped: error })',
      ],
      "table",
    ],
  ],
  "features/project/issues-table-recovery.ts": [
    ["useTableRecovery", "held", ["event.refusal instanceof SendStoppedError"], "table"],
  ],
  "features/search/NewIssueOffer.tsx": [
    [
      "NewIssueSaid",
      "held",
      [
        'stoppedWriteNote("the new issue", "made", { anew: "Pressing Make a new issue again sends it as a new create.", })',
        'stoppedWriteNote(refused.what, "made", { anew: `Nothing here makes it again: open ${filed.issue.key} to see whether it was.`, })',
      ],
      "newIssueOffer",
    ],
  ],
  "features/search/SendToAgentOffer.tsx": [
    [
      "SendToAgentSaid",
      "held",
      [
        'stoppedWriteNote(`your message to the agent on ${issue}`, "sent", { anew: "Pressing Send this to the agent again sends it as a new message.", })',
      ],
      "sendToAgentOffer",
    ],
  ],
  "features/search/offer.ts": [
    ["unconfirmedWrite", "held", ["error instanceof SendStoppedError"], "newIssueOffer"],
  ],
  "features/settings/AgentTokensSection.tsx": [
    [
      "AgentTokensSection",
      "hook-render",
      ['stoppedNote(createToken, "the new agent token", "made")'],
    ],
  ],
  "features/settings/ArchitectureSourcesSection.tsx": [
    [
      "ArchitectureSourcesSection",
      "hook-render",
      [
        'stoppedNote(saveSource, "the architecture source", "saved")',
        'stoppedNote( deleteSource, `the removal of ${sourceName(deleteRefused)}`, "made" )',
        'stoppedNote( refreshSource, `the refresh of ${sourceName(refreshRefused)}`, "made" )',
      ],
    ],
  ],
  "features/settings/LegionDaemonsSection.tsx": [
    [
      "onError",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote(`the Legion daemon of ${variables.project}`, "saved", { method: "PUT", stopped: error, })',
        "error instanceof SendStoppedError",
        'stoppedWriteNote(`the removal of ${named}\'s Legion daemon`, "made", { method: "DELETE", stopped: error, })',
      ],
      "daemons",
    ],
  ],
  "features/settings/ProjectsSection.tsx": [
    ["ProjectsSection", "hook-render", ['stoppedNote(createProject, "the new project", "made")']],
    [
      "useProjectSettingWrite",
      "held",
      [
        "error instanceof SendStoppedError",
        'stoppedWriteNote(what, "saved", { method, stopped: error })',
      ],
      "projects",
    ],
  ],
  "features/writes/useKeyedWrite.ts": [
    ["endedStopped", "hook-render", ["write.error instanceof SendStoppedError"]],
    [
      "stoppedNote",
      "hook-render",
      ["stoppedWriteNote(what, made, { method: write.method, stopped: write.error })"],
    ],
    [
      "mutationFn",
      "not-shown",
      ["error instanceof SendStoppedError"],
      "Records the refused store row so the live mutation resets; shows no note here.",
    ],
    [
      "useKeyedWrite",
      "not-shown",
      ["mutation.error instanceof SendStoppedError", "mutation.error instanceof SendStoppedError"],
    ],
    ["isStoppedRow", "store-row", ["row.refusal instanceof SendStoppedError"]],
    ["keptRefusal", "store-row", ["row.refusal instanceof SendStoppedError"]],
    [
      "keptNote",
      "store-row",
      ["stoppedWriteNote(what, made, { method: kept.method, stopped: kept.refusal })"],
    ],
    [
      "useSubjectWrites",
      "store-row",
      ["outcome.refusal instanceof SendStoppedError"],
      "Makes the kept note, which reads the store's row, an alert on the surface that retried it.",
    ],
  ],
};

function expressionName(node: ts.Expression, mod: Mod): string | undefined {
  if (ts.isParenthesizedExpression(node)) return expressionName(node.expression, mod);
  if (ts.isIdentifier(node)) return mod.imports.get(node.text)?.name ?? node.text;
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  return undefined;
}

function isSite(node: ts.Node, mod: Mod): boolean {
  if (ts.isCallExpression(node))
    return Object.hasOwn(notes, expressionName(node.expression, mod) ?? "");
  return (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind === ts.SyntaxKind.InstanceOfKeyword &&
    Object.hasOwn(errors, expressionName(node.right, mod) ?? "")
  );
}

function functionName(node: ts.Node): string | undefined {
  if (!ts.isFunctionLike(node)) return undefined;
  if (node.name !== undefined) return node.name.getText();
  const parent = node.parent;
  if (ts.isVariableDeclaration(parent) || ts.isPropertyAssignment(parent)) {
    return parent.name.getText();
  }
  return undefined;
}

function enclosingFunction(node: ts.Node): string {
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    const name = functionName(parent);
    if (name !== undefined) return name;
  }
  return "<module>";
}

function heldContext(node: ts.Node): boolean {
  for (
    let from = node, parent = node.parent;
    parent !== undefined;
    from = parent, parent = parent.parent
  ) {
    if (ts.isCatchClause(parent) || functionName(parent) === "onError") return true;
    if (!ts.isCallExpression(parent)) continue;
    const callee = calleeName(parent);
    const arg = (parent.arguments as readonly ts.Node[]).indexOf(from);
    if (
      arg >= 0 &&
      (callee?.startsWith("set") || callee === "catch" || (callee === "then" && arg === 1))
    ) {
      return true;
    }
  }
  return false;
}

function hasListeners(mod: Mod, listeners: readonly string[]): boolean {
  const missing = new Set(listeners);
  function visit(node: ts.Node): true | undefined {
    if (ts.isCallExpression(node)) {
      missing.delete(text(node.expression));
      if (missing.size === 0) return true;
    }
    return ts.forEachChild(node, visit);
  }
  return visit(mod.sf) === true;
}

test("every surface that holds a stopped note shows it only while the store holds the write", () => {
  const program = readProgram(root);
  const remaining = new Map<string, Group[]>();
  for (const [file, groups] of Object.entries(entries)) {
    for (const group of groups) {
      const [fn, , sites] = group;
      for (const source of sites) {
        const key = JSON.stringify([file, fn, source]);
        const matches = remaining.get(key);
        if (matches === undefined) remaining.set(key, [group]);
        else matches.push(group);
      }
    }
  }
  const failures: string[] = [];
  const seenHolders = new Set<string>();
  let count = 0;

  for (const mod of program.mods.values()) {
    if (Object.hasOwn(storeFiles, mod.rel)) continue;
    const visit = (node: ts.Node) => {
      if (isSite(node, mod)) {
        count++;
        const site = JSON.stringify([mod.rel, enclosingFunction(node), text(node)]);
        const matches = remaining.get(site);
        const entry = matches?.shift();
        if (entry === undefined) {
          failures.push(`${where(node)}: UNKNOWN ${site}`);
        } else {
          if (matches?.length === 0) remaining.delete(site);
          const [, kind, , detail] = entry;
          if (kind === "held") {
            if (detail === undefined || !Object.hasOwn(holders, detail)) {
              failures.push(`${where(node)}: held entry does not name a holder`);
            } else {
              seenHolders.add(detail);
            }
          } else if (
            (kind === "hook-render" || kind === "not-shown") &&
            heldContext(node) &&
            !detail
          ) {
            failures.push(
              `${where(node)}: ${kind} inside an error handler or setter needs a reason`
            );
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(mod.sf);
  }

  if (count === 0) failures.push("UNKNOWN: no stopped-note sites found");
  console.log(`Stopped-note census: ${count} sites`);
  for (const site of remaining.keys()) failures.push(`No longer found: ${site}`);
  for (const [name, holder] of Object.entries(holders)) {
    if (!seenHolders.has(name)) failures.push(`No site names holder ${name}`);
    const mod = program.mods.get(holder.module);
    const listeners = holder.listeners ?? ["useHeldStops", "stillShown"];
    if (mod === undefined || !hasListeners(mod, listeners)) {
      failures.push(`${holder.module}: missing ${listeners.join(" and ")}`);
    }
    try {
      const { titles, unread } = testTitles(join(root, holder.test));
      for (const title of holder.titles) {
        if (!titles.has(title)) {
          failures.push(
            `${holder.test}: missing test ${JSON.stringify(title)} ${unread.join("; ")}`
          );
        }
      }
    } catch (error) {
      failures.push(`${holder.test}: could not read test titles: ${error}`);
    }
  }
  if (failures.length > 0) throw new Error(failures.join("\n"));
});
