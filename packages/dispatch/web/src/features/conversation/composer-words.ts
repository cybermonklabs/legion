import { STOPPED_UPLOAD_WORDS } from "../artifacts/upload-words";
import {
  KEYED_SEND_LATE_TEXT,
  notSentText,
  offlineSurfaceText,
  SEND_KIND_WORDS,
  stillSendingText,
} from "../writes/write-words";
import type { ComposerKind } from "./composer-model";

/**
 * The sentences the mention composer and the parts it draws say in answer to the reader's act, in
 * one module that imports only other modules of words, types and constants of `@legion/contracts`.
 * Every composer reads them here (`MentionComposer.tsx`, `KeptReply.tsx`, `KeptDraftOffers.tsx`,
 * `useKeptDrafts.ts`), and so does a list of words that must load where no component can: the
 * issue page's list is read by a browser spec's Node loader, which cannot load a module that
 * imports a JSON file the way the components do. A sentence that names a session, an author, an
 * address or what a write may have done is cut around that name, and one that differs by the kind
 * of post or by one or many is keyed by it. The words a send says of itself - its mode's command,
 * where it goes, what a stopped one may have done - are a module of their own (`send-words.ts`,
 * which says why), so that a send imports them without the rest of these words.
 */

export const COMPOSER_OFFLINE = {
  comment: offlineSurfaceText(SEND_KIND_WORDS.comment.what),
  message: offlineSurfaceText(SEND_KIND_WORDS.message.what),
} as const;

/** A table of words whose every string may be another host's: the shape of `COMPOSER_WORDS`. */
type WordsLike<T> = { readonly [K in keyof T]: T[K] extends string ? string : WordsLike<T[K]> };

/**
 * What the composer says in answer to the reader's act, on every surface, and what the issue
 * page's box says where its host gives no sentences of its own (`OutlineLook.answers`):
 *
 * - `deletedReply`: Send's refusal of a reply to a post deleted since the reply opened, by the
 *   post's kind, before where the draft goes instead;
 * - `delivery`: what a send to the sessions the draft names would do - the plain mode they take
 *   in place of Send, no mode at all, or not the mode the draft asks for, with the prefixed modes
 *   they would take instead - around the sessions' titles and the modes' names, its verb in one
 *   or many;
 * - `late`: a send past its deadline (`KEYED_SEND_LATE_TEXT`);
 * - `refusals`: why Send refuses an empty draft, a delivery command with nothing after it, and
 *   an edit that waits beside a newer body;
 * - `refused`: a send Dispatch refused, before its words, or the words where it gave none;
 * - `stoppedUpload`: what a file the reader stopped uploading is, and what it may have been.
 */
export const COMPOSER_WORDS = {
  deletedReply: {
    ask: "The ask this reply answers was deleted, so it takes no reply.",
    comment: "The comment this reply answers was deleted, so it takes no reply.",
    message: "The message this reply answers was deleted, so it takes no reply.",
  },
  delivery: {
    deaf: {
      many: " advertise no delivery mode, so sending it records a failed attempt. ",
      one: " advertises no delivery mode, so sending it records a failed attempt. ",
    },
    plain: {
      after: { many: " do not advertise Send.", one: " does not advertise Send." },
      before: "Sending as ",
      between: ": ",
    },
    unsupported: {
      after: ", so sending it records a failed attempt.",
      before: { many: " do not advertise ", one: " does not advertise " },
      instead: {
        after: " instead.",
        article: { aside: "an ", btw: "a " },
        before: " Prefix with ",
        between: " to send it as ",
        or: " or ",
      },
    },
  },
  /** A send past `SEND_DEADLINE_MS` and still tried, by its kind (`sendKind`). */
  late: {
    comment: stillSendingText(SEND_KIND_WORDS.comment.noun, SEND_KIND_WORDS.comment.made),
    message: KEYED_SEND_LATE_TEXT,
  },
  refusals: {
    afterCommand: { after: ".", before: "Type the message after " },
    editChanged: "Use your edit or discard it before you save.",
    empty: "Type a message first.",
    emptyQuestion: "Type the question first.",
  },
  refused: { before: "Couldn't send — ", unanswered: "network error" },
  stoppedUpload: STOPPED_UPLOAD_WORDS,
} as const;

/** The words of `COMPOSER_WORDS` with any strings, as a host gives some (`OutlineAnswers`). */
export type ComposerWords = WordsLike<typeof COMPOSER_WORDS>;

/** The control beside a refusal that drops the draft it handed back. */
export const DISCARD_DRAFT_LABEL = "Discard draft";

/** The words of `KeptReply` around the author's name and the control that goes on with the
 *  reply, by the kind of post it answers (a question's thread is named as a comment's). */
export const KEPT_REPLY_WORDS = {
  after: " is kept. Press ",
  before: { comment: "Your reply to the comment by ", message: "Your reply to the message by " },
  control: { comment: "Reply on that comment", message: "Reply on that message" },
  end: " to go on with it.",
} as const;

/** What a reply kept under a post deleted since says of its send, where that send ended without
 *  Dispatch's verdict (`KeptReplyToDeleted`): one a reload interrupted before any request of it
 *  went out was not sent (`SendInterruptedError`, `notSentText`); one that stopped after its
 *  request went out may have been posted, and is then listed in its thread. */
export const KEPT_REPLY_NOTE = {
  interrupted: notSentText("your reply"),
  unconfirmed:
    "Dispatch has not confirmed this reply: it may have been posted, and if it was, it is listed in this thread.",
} as const;

/** The words of `GoneReply` around the author's name: by the kind of post the reply answered,
 *  what became of that post, and where the reply is kept. */
export const GONE_REPLY_WORDS = {
  answered: " that your reply answered ",
  became: { deleted: "was deleted, so it takes no reply", gone: "is no longer listed" },
  before: { ask: "The ask by ", comment: "The comment by ", message: "The message by " },
  end: ":",
  kept: ". Your reply is kept here",
  waits: ", to use in this field once it is empty",
} as const;

/** The words of a reply typed and never sent for a thread whose suggestion was accepted or rejected
 *  since, which leaves the thread no reply (`KeptReplyToDecided`): around the suggestion's author's
 *  name, by the decision, and where the reply is kept. */
export const DECIDED_REPLY_WORDS = {
  answered: " that your reply answered was ",
  before: "The suggestion by ",
  decided: { accepted: "accepted", rejected: "rejected" },
  kept: ", so its thread offers no reply. Your reply is kept here:",
} as const;

/** The words of `keptAwayLine` around where a draft that answers no reply was written for. */
export const KEPT_MESSAGE_WORDS = {
  after: " is kept. Press Cancel reply to go on with it.",
  before: "The message you wrote ",
} as const;

/** The reader's presses for a draft offered beside a field, which drop it or take it into the
 *  field: for a kept draft, and for an edit that waits beside the comment. */
export const OFFER_LABELS = {
  dropDraft: "Discard my draft",
  dropEdit: "Discard my edit",
  takeEdit: "Use my edit",
  takeHere: "Use it here",
} as const;

/** What an edit written over a body the comment no longer holds says, before the edit. */
export const CHANGED_EDIT_LEAD =
  "This comment changed since you wrote your edit. The field shows the comment as it reads now. Your edit is kept here:";

/** What an editor says, before what failed it, when its read of a comment after Dispatch refused
 *  a save because the comment changed failed: the field may still hold the older body. */
export const CONFLICT_READ_FAILED =
  "Couldn't read this comment as it reads now. Your edit is kept beside it —";

/** What an editor says, before what failed it, when no read of the comment's body has come in
 *  for a save to be held to (`useEditBlocks`): Save waits, and the edit stays in the field. */
export const EDIT_READ_FAILED =
  "Couldn't read this comment, so Save waits until it can. Your edit stays in the field —";

/** What Send says while the read of the comment's body a save waits on is out. */
export const EDIT_READING = "Reading the comment…";

/** What an Inbox reply's composer says while Send is held through the read after its send. */
export const MESSAGE_SENT_TEXT = "Your message is sent.";

/** The words of an edit an earlier version of the page kept, which it saved over the old edit
 *  route that held no save to the body it was made over, and which this page never saves again
 *  (`SentRequest.edit.olderBuild`): what the editor says
 *  before the edit where its read found the comment does not hold it (`notHeld`), and where that
 *  read failed or was stopped, so whether the edit was saved is not known (`unchecked`); what the
 *  line under it says, before what failed the read (`readFailed`), or where the reader stopped it
 *  (`stopped`), and while the read is past its deadline (`checking`); and its control, which reads
 *  the comment again (`checkAgain`). */
export const KEPT_EDIT_WORDS = {
  checkAgain: "Check again",
  checkingNow: "Checking whether your edit was saved. This page sends nothing.",
  checking: "Still checking whether your edit was saved. This page sends nothing meanwhile.",
  notHeld:
    "An earlier version of this page kept your edit, and this comment does not hold it, so this page sent nothing. The field shows the comment as it reads now. Your edit is kept here:",
  notHeldInPending:
    "This comment does not hold your kept edit. Open its editor to compare it with the current comment. Nothing was sent.",
  readFailed: "Couldn't read this comment to check whether your edit was saved —",
  stopped: "You stopped the check of whether your edit was saved.",
  unchecked:
    "An earlier version of this page kept your edit. This page could not yet check whether it was saved, so it sent nothing. The field shows the comment as this page last read it. Your edit is kept here:",
} as const;

/** The words of `writtenElsewhere`: of a refused reply whose post the host no longer lists or
 *  lists deleted, by the post's kind and what became of it (`gone`); of one whose post stands
 *  (`reply`); and around where a refused message that answers no reply was written for
 *  (`address`). */
export const WRITTEN_ELSEWHERE_WORDS = {
  address: {
    after: ". Go back to it to send it, or discard it.",
    before: "This message was written ",
  },
  gone: {
    after: ". Discard it to write here.",
    became: { deleted: "was deleted, which takes no reply", gone: "is no longer listed" },
    before: {
      ask: "This message was written as a reply to an ask that ",
      comment: "This message was written as a reply to a comment that ",
      message: "This message was written as a reply to a message that ",
    },
  },
  reply:
    "This message was written as a reply. Reply to that message again to send it, or discard it.",
} as const;

export const PENDING_SEND_WORDS = {
  signOut: "Waiting for a sign-out in another tab",
  waiting: "Waiting to send",
  sending: "Sending…",
} as const;

export const DISCARD_DRAFT_WORDS = {
  prompt: "Discard draft?",
  discard: "Discard",
  keep: "Keep",
} as const;

export const DELETED_REPLY_WAY = "Press Cancel reply to send it as a message that answers none.";
export const CLOSED_SEND_TEXT = "This issue is closed. Reopen it to send.";
export const OFFERED_DRAFT_SEND_TEXT = "Use your draft or discard it before you send.";
export const REPLACEMENT_LEAD = "Replace with:";

export function composerRefusedText(reason: string): string {
  return `${COMPOSER_WORDS.refused.before}${reason}`;
}

export function uploadPastedElsewhereText(what: string): string {
  return `This file was pasted ${what}. Go back to it to try the upload again.`;
}

export function oneUploadLandedElsewhereText(what: string): string {
  return `The file pasted ${what} is uploaded. Its reference joins the message when you go back to it.`;
}

export function uploadLandedElsewhereText(n: number, what: string): string {
  return n === 1
    ? oneUploadLandedElsewhereText(what)
    : `The ${n} files pasted ${what} are uploaded. Their references join the message when you go back to it.`;
}

export function keptDraftLead(label: string, what?: string): string {
  return `You wrote this draft${what === undefined ? "" : ` as ${what},`} for other words: “${label}”. It is kept here:`;
}

/** Each kind as a kept draft names the one it was written as (`keptDraftLead`), beside a compose
 *  of another (`KeptDraftOffers`) or in the margin's list of what its compose kept
 *  (`MarginKeptDrafts`). */
export const DRAFT_KIND_WORDS: Readonly<Record<ComposerKind, string>> = {
  ask: "an ask",
  comment: "a comment",
  suggestion: "a suggestion",
};
