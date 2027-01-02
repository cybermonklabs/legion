import { KEYED_SEND_LATE_TEXT, notSentText } from "../writes/write-words";

type WordsLike<T> = { readonly [K in keyof T]: T[K] extends string ? string : WordsLike<T[K]> };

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
      thread: " An agent that wrote in this thread still gets the text, as an ordinary card.",
    },
  },
  late: KEYED_SEND_LATE_TEXT,
  refusals: {
    afterCommand: { after: ".", before: "Type the message after " },
    editChanged: "Use your edit or discard it before you save.",
    empty: "Type a comment first.",
    emptyQuestion: "Type the question first.",
  },
  refused: { before: "Couldn't send — ", unanswered: "network error" },
} as const;

export type ComposerWords = WordsLike<typeof COMPOSER_WORDS>;

export const DISCARD_DRAFT_LABEL = "Discard draft";

export const KEPT_REPLY_WORDS = {
  after: " is kept. Press ",
  before: { comment: "Your reply to the comment by ", message: "Your reply to the message by " },
  control: { comment: "Reply on that comment", message: "Reply on that message" },
  end: " to go on with it.",
} as const;

export const KEPT_REPLY_NOTE = {
  interrupted: notSentText("your reply"),
  unconfirmed:
    "Dispatch has not confirmed this reply: it may have been posted, and if it was, it is listed in this thread.",
} as const;

export const GONE_REPLY_WORDS = {
  answered: " that your reply answered ",
  became: { deleted: "was deleted, so it takes no reply", gone: "is no longer listed" },
  before: { ask: "The ask by ", comment: "The comment by ", message: "The message by " },
  end: ":",
  kept: ". Your reply is kept here",
  waits: ", to use in this field once it is empty",
} as const;

export const DECIDED_REPLY_WORDS = {
  answered: " that your reply answered was ",
  before: "The suggestion by ",
  decided: { accepted: "accepted", rejected: "rejected" },
  kept: ", so its thread offers no reply. Your reply is kept here:",
} as const;

export const KEPT_MESSAGE_WORDS = {
  after: " is kept. Press Cancel reply to go on with it.",
  before: "The message you wrote ",
} as const;

export const OFFER_LABELS = {
  dropDraft: "Discard my draft",
  dropEdit: "Discard my edit",
  takeEdit: "Use my edit",
  takeHere: "Use it here",
} as const;

export const OFFER_REFUSAL = "Use your draft or discard it before you send.";

export const THREAD_UNREAD_REFUSAL = "Send waits until the thread loads.";

export const CHANGED_EDIT_LEAD =
  "This comment changed since you wrote your edit. The field shows the comment as it reads now. Your edit is kept here:";

export const CONFLICT_READ_FAILED =
  "Couldn't read this comment as it reads now. Your edit is kept beside it —";

export const EDIT_READ_FAILED =
  "Couldn't read this comment, so Save waits until it can. Your edit stays in the field —";

export const EDIT_READING = "Reading the comment…";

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
